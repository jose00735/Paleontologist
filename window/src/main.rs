//! Paleontologist's window. Servo draws the interface in ../ui; everything it asks for is passed to
//! `paleontologist api`, which does the work and answers in lines of JSON.
use euclid::Scale;
use http::{HeaderMap, HeaderValue, StatusCode, header::CONTENT_TYPE};
use servo::{
    Code, Cursor, DevicePoint, EventLoopWaker, InputEvent, Key, KeyState, KeyboardEvent, Location, Modifiers, MouseButton, MouseButtonAction,
    MouseButtonEvent, MouseMoveEvent, NamedKey, RenderingContext, Servo, ServoBuilder, WebResourceLoad, WebResourceResponse, WebView,
    WebViewBuilder, WebViewDelegate, WheelDelta, WheelEvent, WheelMode, WindowRenderingContext,
};
use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::error::Error;
use std::io::{BufRead, BufReader, Write};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::rc::Rc;
use winit::application::ApplicationHandler;
use winit::event::{ElementState, MouseButton as WinitButton, MouseScrollDelta, WindowEvent};
use winit::event_loop::{ActiveEventLoop, EventLoop, EventLoopProxy};
use winit::keyboard::{Key as WinitKey, ModifiersState, NamedKey as WinitNamed, PhysicalKey};
use winit::platform::wayland::WindowAttributesExtWayland;
use winit::raw_window_handle::{HasDisplayHandle, HasWindowHandle};
use winit::window::{CursorIcon, Window, WindowId};

/// Only exists inside this program: requests to it never reach the network.
const HOME: &str = "http://paleontologist.invalid/";
const FILES: [(&str, &str, &str); 5] = [
    ("", "text/html; charset=utf-8", include_str!("../ui/index.html")),
    ("style.css", "text/css; charset=utf-8", include_str!("../ui/style.css")),
    ("app.js", "text/javascript; charset=utf-8", include_str!("../ui/app.js")),
    ("bone.svg", "image/svg+xml", include_str!("../ui/bone.svg")),
    ("icons.js", "text/javascript; charset=utf-8", include_str!("../ui/icons.js")),
];

enum Event {
    Wake,
    /// A line of the engine.
    Line(String),
    EngineEnded,
}

struct State {
    window: Window,
    servo: Servo,
    context: Rc<WindowRenderingContext>,
    webview: RefCell<Option<WebView>>,
    mouse: Cell<DevicePoint>,
    keys: Cell<ModifiersState>,
    engine: RefCell<ChildStdin>,
    waiting: RefCell<HashMap<u64, WebResourceLoad>>,
    next: Cell<u64>,
    disk: Option<String>,
}

impl State {
    fn script(&self, js: String) {
        if let Some(v) = &*self.webview.borrow() {
            v.evaluate_javascript(js, |r| if let Err(e) = r { eprintln!("interface: {e:?}") });
        }
    }
    fn ask(&self, load: WebResourceLoad, question: &str) {
        let Ok(serde_json::Value::Object(mut q)) = serde_json::from_str(question) else { return send(load, StatusCode::BAD_REQUEST, "text/plain", "not a request") };
        let id = self.next.get() + 1;
        self.next.set(id);
        q.insert("id".into(), id.into());
        self.waiting.borrow_mut().insert(id, load);
        if writeln!(self.engine.borrow_mut(), "{}", serde_json::Value::Object(q)).is_err() {
            self.engine_ended();
        }
    }
    fn line(&self, line: &str) {
        let Ok(v) = serde_json::from_str::<serde_json::Value>(line) else { return };
        match v["id"].as_u64() {
            Some(id) => if let Some(load) = self.waiting.borrow_mut().remove(&id) { send(load, StatusCode::OK, "application/json", line) },
            None => self.script(format!("news({v})")),
        }
    }
    fn engine_ended(&self) {
        for (_, load) in self.waiting.borrow_mut().drain() {
            send(load, StatusCode::OK, "application/json", r#"{"error":"Paleontologist's engine stopped. Close this window and open it again."}"#);
        }
    }
}

impl WebViewDelegate for State {
    fn notify_new_frame_ready(&self, _: WebView) {
        self.window.request_redraw();
    }
    fn notify_cursor_changed(&self, _: WebView, cursor: Cursor) {
        self.window.set_cursor(match cursor {
            Cursor::Pointer => CursorIcon::Pointer,
            Cursor::Text => CursorIcon::Text,
            Cursor::NotAllowed => CursorIcon::NotAllowed,
            Cursor::Progress => CursorIcon::Progress,
            Cursor::Wait => CursorIcon::Wait,
            _ => CursorIcon::Default,
        });
    }
    fn load_web_resource(&self, _: WebView, load: WebResourceLoad) {
        let url = load.request().url.clone().into_url();
        if url.scheme() == "data" {
            return; // written inside the page: Servo reads it itself
        }
        if !url.as_str().starts_with(HOME) {
            return send(load, StatusCode::FORBIDDEN, "text/plain", "blocked"); // the interface has no business on the network
        }
        match url.path().trim_start_matches('/') {
            "ask" => {
                let q = url.query_pairs().find(|(k, _)| k == "q").map(|(_, v)| v.into_owned()).unwrap_or_default();
                self.ask(load, &q);
            }
            "start" => send(load, StatusCode::OK, "application/json", &serde_json::json!({ "disk": self.disk }).to_string()),
            path => match FILES.iter().find(|f| f.0 == path) {
                Some((_, kind, text)) => send(load, StatusCode::OK, kind, text),
                None => send(load, StatusCode::NOT_FOUND, "text/plain", "not found"),
            },
        }
    }
    fn request_navigation(&self, _: WebView, request: servo::NavigationRequest) {
        if request.url.as_str().starts_with(HOME) { request.allow() } else { request.deny() }
    }
    fn show_console_message(&self, _: WebView, _: servo::ConsoleLogLevel, message: String) {
        eprintln!("interface: {message}");
    }
}

fn send(load: WebResourceLoad, status: StatusCode, kind: &'static str, body: &str) {
    let mut headers = HeaderMap::new();
    headers.insert(CONTENT_TYPE, HeaderValue::from_static(kind));
    let url = load.request().url.clone().into_url();
    let mut answer = load.intercept(WebResourceResponse::new(url).headers(headers).status_code(status));
    answer.send_body_data(body.as_bytes().to_vec());
    answer.finish();
}

struct App {
    proxy: EventLoopProxy<Event>,
    disk: Option<String>,
    engine: Option<Child>,
    state: Option<Rc<State>>,
}

impl App {
    fn open(&mut self, events: &ActiveEventLoop) -> Result<Rc<State>, Box<dyn Error>> {
        let program = std::env::var("PALEONTOLOGIST").unwrap_or_else(|_| "paleontologist".into());
        let mut engine = Command::new(&program).arg("api").stdin(Stdio::piped()).stdout(Stdio::piped()).spawn().map_err(|e| format!("{program}: {e}"))?;
        let (to, from) = (engine.stdin.take().expect("piped"), engine.stdout.take().expect("piped"));
        self.engine = Some(engine);
        let proxy = self.proxy.clone();
        std::thread::spawn(move || {
            for line in BufReader::new(from).lines().map_while(Result::ok) {
                let _ = proxy.send_event(Event::Line(line));
            }
            let _ = proxy.send_event(Event::EngineEnded);
        });

        let attributes = Window::default_attributes().with_title("Paleontologist").with_name("paleontologist", "paleontologist")
            .with_inner_size(winit::dpi::LogicalSize::new(1080, 700)).with_min_inner_size(winit::dpi::LogicalSize::new(720, 460));
        let window = events.create_window(attributes)?;
        let context = WindowRenderingContext::new(events.display_handle()?, window.window_handle()?, window.inner_size()).map_err(|e| format!("no graphics: {e:?}"))?;
        let _ = context.make_current();
        let servo = ServoBuilder::default().event_loop_waker(Box::new(Waker(self.proxy.clone()))).build();
        let scale = window.scale_factor() as f32;
        let s = Rc::new(State {
            window, servo, context: Rc::new(context), webview: RefCell::default(), mouse: Cell::default(), keys: Cell::default(),
            engine: RefCell::new(to), waiting: RefCell::default(), next: Cell::default(), disk: self.disk.clone(),
        });
        let view = WebViewBuilder::new(&s.servo, s.context.clone()).url(HOME.parse()?).hidpi_scale_factor(Scale::new(scale)).delegate(s.clone()).build();
        view.set_focused(true);
        view.show();
        *s.webview.borrow_mut() = Some(view);
        Ok(s)
    }
}

impl ApplicationHandler<Event> for App {
    fn resumed(&mut self, events: &ActiveEventLoop) {
        if self.state.is_none() {
            match self.open(events) {
                Ok(s) => self.state = Some(s),
                Err(e) => {
                    eprintln!("paleontologist: {e}");
                    events.exit();
                }
            }
        }
    }

    fn user_event(&mut self, _: &ActiveEventLoop, event: Event) {
        let Some(s) = &self.state else { return };
        match event {
            Event::Wake => {}
            Event::Line(l) => s.line(&l),
            Event::EngineEnded => s.engine_ended(),
        }
        s.servo.spin_event_loop();
    }

    fn window_event(&mut self, events: &ActiveEventLoop, _: WindowId, event: WindowEvent) {
        let Some(s) = self.state.clone() else { return };
        let Some(view) = s.webview.borrow().clone() else { return };
        match event {
            WindowEvent::CloseRequested => events.exit(),
            WindowEvent::RedrawRequested => {
                let _ = s.context.make_current();
                view.paint();
                s.context.present();
            }
            WindowEvent::Resized(size) if size.width > 0 && size.height > 0 => view.resize(size),
            WindowEvent::ScaleFactorChanged { scale_factor, .. } => view.set_hidpi_scale_factor(Scale::new(scale_factor as f32)),
            WindowEvent::DroppedFile(path) => s.script(format!("openDisk({})", serde_json::json!(path))),
            WindowEvent::ModifiersChanged(m) => s.keys.set(m.state()),
            WindowEvent::CursorMoved { position, .. } => {
                let p = DevicePoint::new(position.x as f32, position.y as f32);
                s.mouse.set(p);
                view.notify_input_event(InputEvent::MouseMove(MouseMoveEvent::new(p.into())));
            }
            WindowEvent::MouseInput { state, button, .. } => {
                let button = match button {
                    WinitButton::Left => MouseButton::Primary,
                    WinitButton::Right => MouseButton::Secondary,
                    WinitButton::Back if state == ElementState::Pressed => return s.script("goUp()".into()),
                    _ => return,
                };
                let action = if state == ElementState::Pressed { MouseButtonAction::Down } else { MouseButtonAction::Up };
                view.notify_input_event(InputEvent::MouseButton(MouseButtonEvent::new(action, button, s.mouse.get().into())));
            }
            WindowEvent::MouseWheel { delta, .. } => {
                let (x, y, mode) = match delta {
                    MouseScrollDelta::LineDelta(x, y) => (x as f64 * 76.0, y as f64 * 76.0, WheelMode::DeltaLine),
                    MouseScrollDelta::PixelDelta(d) => (d.x, d.y, WheelMode::DeltaPixel),
                };
                view.notify_input_event(InputEvent::Wheel(WheelEvent::new(WheelDelta { x, y, z: 0.0, mode }, s.mouse.get().into(), Modifiers::default())));
            }
            WindowEvent::KeyboardInput { event, .. } => {
                let code = match event.physical_key {
                    PhysicalKey::Code(k) => format!("{k:?}").parse().unwrap_or(Code::Unidentified),
                    _ => Code::Unidentified,
                };
                if let Some(key) = key(&event.logical_key) {
                    let (state, held) = (if event.state == ElementState::Pressed { KeyState::Down } else { KeyState::Up }, s.keys.get());
                    let mut m = Modifiers::empty();
                    m.set(Modifiers::SHIFT, held.shift_key());
                    m.set(Modifiers::CONTROL, held.control_key());
                    m.set(Modifiers::ALT, held.alt_key());
                    view.notify_input_event(InputEvent::Keyboard(KeyboardEvent::new_without_event(state, key, code, Location::Standard, m, event.repeat, false)));
                }
            }
            _ => {}
        }
        s.servo.spin_event_loop();
    }
}

fn key(k: &WinitKey) -> Option<Key> {
    Some(match k {
        WinitKey::Character(c) => Key::Character(c.to_string()),
        WinitKey::Named(n) => Key::Named(match n {
            WinitNamed::Space => return Some(Key::Character(" ".into())),
            WinitNamed::ArrowLeft => NamedKey::ArrowLeft,
            WinitNamed::ArrowRight => NamedKey::ArrowRight,
            WinitNamed::ArrowUp => NamedKey::ArrowUp,
            WinitNamed::ArrowDown => NamedKey::ArrowDown,
            WinitNamed::Enter => NamedKey::Enter,
            WinitNamed::Escape => NamedKey::Escape,
            WinitNamed::Backspace => NamedKey::Backspace,
            WinitNamed::Delete => NamedKey::Delete,
            WinitNamed::Tab => NamedKey::Tab,
            WinitNamed::PageUp => NamedKey::PageUp,
            WinitNamed::PageDown => NamedKey::PageDown,
            WinitNamed::Home => NamedKey::Home,
            WinitNamed::End => NamedKey::End,
            WinitNamed::Shift => NamedKey::Shift,
            WinitNamed::Control => NamedKey::Control,
            _ => return None,
        }),
        _ => return None,
    })
}

#[derive(Clone)]
struct Waker(EventLoopProxy<Event>);
impl EventLoopWaker for Waker {
    fn clone_box(&self) -> Box<dyn EventLoopWaker> {
        Box::new(self.clone())
    }
    fn wake(&self) {
        let _ = self.0.send_event(Event::Wake);
    }
}

fn main() -> Result<(), Box<dyn Error>> {
    let _ = rustls::crypto::aws_lc_rs::default_provider().install_default();
    let events = EventLoop::<Event>::with_user_event().build()?;
    let mut app = App { proxy: events.create_proxy(), disk: std::env::args().nth(1), engine: None, state: None };
    let result = events.run_app(&mut app);
    // Closing its input ends the engine. What is mounted stays mounted: that is done by programs of their own.
    if let Some(mut e) = app.engine.take() {
        let _ = e.kill();
        let _ = e.wait();
    }
    if let Err(e) = &result {
        eprintln!("{e}");
    }
    let _ = std::io::stdout().flush();
    // What Servo's script engine does when a program ends normally crashes, so end without it.
    // SAFETY: nothing after this needs the skipped handlers.
    unsafe { libc::_exit(result.is_err() as i32) }
}
