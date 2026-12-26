//go:build linux

package main

// "paleontologist api" is the engine behind the window: one JSON request per line on stdin, one JSON answer per line
// on stdout. Requests carry an id; lines without one are news, such as the progress of a copy.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"paleontologist/vfs"
)

type request struct {
	ID        int      `json:"id"`
	Do        string   `json:"do"`
	Disk      string   `json:"disk"`
	Partition int      `json:"partition"`
	Path      string   `json:"path"`
	Paths     []string `json:"paths"`
	To        string   `json:"to"`
	Text      string   `json:"text"`
}

type engine struct {
	mu   sync.Mutex // guards out, open and stop
	out  *json.Encoder
	open map[string]*opened
	stop context.CancelFunc
}

func cmdAPI() error {
	e := &engine{out: json.NewEncoder(os.Stdout), open: map[string]*opened{}}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 4<<20)
	for in.Scan() {
		var r request
		if err := json.Unmarshal(in.Bytes(), &r); err != nil {
			continue
		}
		go func() {
			v, err := e.answer(r)
			if err != nil {
				e.say(map[string]any{"id": r.ID, "error": err.Error()})
			} else {
				e.say(map[string]any{"id": r.ID, "ok": v})
			}
		}()
	}
	return nil // the window is gone; what is mounted stays mounted
}

func (e *engine) say(v any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.out.Encode(v)
}

// use keeps partitions open, so that moving through folders is quick.
func (e *engine) use(disk string, partition int) (*opened, error) {
	key := fmt.Sprintf("%s\x00%d", disk, partition)
	e.mu.Lock()
	op := e.open[key]
	e.mu.Unlock()
	if op != nil {
		return op, nil
	}
	op, err := openAll(disk, &opts{partition: partition})
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if o := e.open[key]; o != nil {
		op.disk.Close()
		return o, nil
	}
	e.open[key] = op
	return op, nil
}

func (e *engine) answer(r request) (v any, err error) {
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("this part of the disk is damaged (%v)", x)
		}
	}()
	switch r.Do {
	case "open":
		if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(r.Disk, "~/") {
			r.Disk = filepath.Join(home, r.Disk[2:])
		}
		if st, err := os.Stat(r.Disk); err == nil && st.IsDir() {
			return nil, fmt.Errorf("%s is a folder, not a disk", r.Disk)
		}
		d, err := describe(r.Disk)
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("there is no file %s", r.Disk)
		}
		if err != nil {
			return nil, err
		}
		if len(d.Partitions) == 1 && d.Partitions[0].Number == 0 && !d.Partitions[0].Readable && d.Partitions[0].FS == "" {
			return nil, fmt.Errorf("%s does not look like a disk", d.Name)
		}
		remember(d.Path, true)
		return d, nil
	case "recent":
		return recent(), nil
	case "forget":
		remember(r.Disk, false)
		return recent(), nil
	case "list":
		op, err := e.use(r.Disk, r.Partition)
		if err != nil {
			return nil, err
		}
		return list(op, r.Path)
	case "find":
		op, err := e.use(r.Disk, r.Partition)
		if err != nil {
			return nil, err
		}
		found := []fileInfo{}
		end := time.Now().Add(20 * time.Second)
		err = find(op, r.Path, r.Text, func(x fileInfo) error {
			found = append(found, x)
			if len(found) >= 500 || time.Now().After(end) {
				return errEnough
			}
			return nil
		})
		if err != nil && err != errEnough {
			return nil, err
		}
		return map[string]any{"found": found, "more": err == errEnough}, nil
	case "mounts":
		return listMounts(), nil
	case "mount":
		return mountInBackground(r.Disk, &opts{partition: r.Partition})
	case "unmount":
		return unmount(r.Path)
	case "show":
		return nil, exec.Command("xdg-open", r.Path).Start()
	case "pick-disk":
		return pick("Open a virtual disk", false)
	case "pick-folder":
		return pick("Copy to", true)
	case "copy":
		return e.copy(r)
	case "theme":
		return dark(), nil
	case "stop":
		e.mu.Lock()
		if e.stop != nil {
			e.stop()
		}
		e.mu.Unlock()
		return nil, nil
	case "look":
		return nil, e.look(r)
	}
	return nil, errors.New("unknown request")
}

// copy takes files and folders out of the disk and reports how far it is.
func (e *engine) copy(r request) (any, error) {
	op, err := e.use(r.Disk, r.Partition)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	e.mu.Lock()
	if e.stop != nil {
		e.mu.Unlock()
		stop()
		return nil, errors.New("something else is still being copied")
	}
	e.stop = stop
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.stop = nil
		e.mu.Unlock()
		stop()
	}()
	x := &extractor{fs: op.fs, start: time.Now(), ctx: ctx}
	x.progress = func(name string) {
		e.say(map[string]any{"news": "copy", "files": x.files, "bytes": x.bytes, "name": name})
	}
	x.problem = func(file string, err error) {
		if len(x.problems) < 50 {
			x.problems = append(x.problems, file+": "+err.Error())
		}
	}
	for _, p := range r.Paths {
		p = strings.Trim(p, "/")
		n, err := vfs.Resolve(op.fs, op.root, p, true)
		if err != nil {
			return nil, fmt.Errorf("/%s: not found", p)
		}
		name := path.Base("/" + p)
		if p == "" {
			name = safeName(op.label())
		}
		to := filepath.Join(r.To, safeName(name))
		if _, err := os.Lstat(to); err == nil {
			return nil, fmt.Errorf("%s already exists, so nothing was copied over it", to)
		}
		if err := x.copy(n, to, 0); err != nil {
			if ctx.Err() != nil {
				break
			}
			x.failed++
			x.problem(to, err)
		}
	}
	return map[string]any{"files": x.files, "folders": x.dirs, "bytes": x.bytes, "skipped": x.skipped, "failed": x.failed,
		"problems": x.problems, "stopped": ctx.Err() != nil, "to": r.To}, nil
}

// look copies one file to the cache and opens it with its usual program.
func (e *engine) look(r request) error {
	op, err := e.use(r.Disk, r.Partition)
	if err != nil {
		return err
	}
	n, err := vfs.Resolve(op.fs, op.root, strings.Trim(r.Path, "/"), true)
	if err != nil {
		return err
	}
	switch strings.ToLower(path.Ext(r.Path)) {
	case ".exe", ".com", ".bat", ".cmd", ".msi", ".scr", ".lnk", ".desktop", ".sh", ".run", ".appimage", ".jar", ".vbs", ".ps1", ".js", ".py":
		return errors.New("programs and scripts are not started from inside a disk. Copy the file out if you need it")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(cache, "paleontologist", "looked-at")
	os.RemoveAll(dir) // only the last one is kept
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	to := filepath.Join(dir, safeName(path.Base(r.Path)))
	if err := (&extractor{fs: op.fs, ctx: context.Background()}).copy(n, to, 0); err != nil {
		return err
	}
	return exec.Command("xdg-open", to).Start()
}

// ---- The disks that were opened before
func stateFile() string {
	d := os.Getenv("XDG_STATE_HOME")
	if d == "" {
		home, _ := os.UserHomeDir()
		d = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(d, "paleontologist", "recent.json")
}

type recentDisk struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Folder  string `json:"folder"`
	Missing bool   `json:"missing"`
}

func recent() []recentDisk {
	var paths []string
	b, _ := os.ReadFile(stateFile())
	json.Unmarshal(b, &paths)
	out := []recentDisk{}
	for _, p := range paths {
		_, err := os.Stat(p)
		out = append(out, recentDisk{p, filepath.Base(p), filepath.Dir(p), err != nil})
	}
	return out
}

var remembering sync.Mutex

func remember(disk string, keep bool) {
	remembering.Lock()
	defer remembering.Unlock()
	paths := []string{}
	if keep {
		paths = append(paths, disk)
	}
	for _, r := range recent() {
		if r.Path != disk && len(paths) < 12 {
			paths = append(paths, r.Path)
		}
	}
	b, _ := json.Marshal(paths)
	os.MkdirAll(filepath.Dir(stateFile()), 0o700)
	os.WriteFile(stateFile(), b, 0o600)
}

// pick shows the desktop's own file dialog. It returns "" when nothing was chosen.
func pick(title string, folder bool) (string, error) {
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		return "", errors.New("the file dialog is not available here. Type the path instead")
	}
	defer bus.Close()
	bus.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.portal.Request"))
	answers := make(chan *dbus.Signal, 8)
	bus.Signal(answers)
	type filter struct {
		Name  string
		Rules []struct {
			Kind    uint32
			Pattern string
		}
	}
	rule := func(name string, globs ...string) filter {
		f := filter{Name: name}
		for _, g := range globs {
			f.Rules = append(f.Rules, struct {
				Kind    uint32
				Pattern string
			}{0, g})
		}
		return f
	}
	o := map[string]dbus.Variant{"directory": dbus.MakeVariant(folder), "modal": dbus.MakeVariant(true)}
	if !folder {
		o["filters"] = dbus.MakeVariant([]filter{rule("Virtual disks", "*.vmdk", "*.VMDK", "*.img", "*.raw", "*.IMG"), rule("All files", "*")})
	}
	var handle dbus.ObjectPath
	if err := bus.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop").
		Call("org.freedesktop.portal.FileChooser.OpenFile", 0, "", title, o).Store(&handle); err != nil {
		return "", errors.New("the file dialog is not available here. Type the path instead")
	}
	for s := range answers {
		if s.Path != handle || len(s.Body) < 2 {
			continue
		}
		result, _ := s.Body[1].(map[string]dbus.Variant)
		uris, _ := result["uris"].Value().([]string)
		if len(uris) == 0 {
			return "", nil
		}
		return pathOf(uris[0])
	}
	return "", nil
}

func pathOf(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return "", errors.New("only files on this computer can be used")
	}
	return u.Path, nil
}

// dark tells whether the desktop uses a dark look.
func dark() bool {
	if t := os.Getenv("PALEONTOLOGIST_THEME"); t != "" {
		return t == "dark"
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	defer bus.Close()
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	var v dbus.Variant
	err = bus.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop").
		CallWithContext(ctx, "org.freedesktop.portal.Settings.ReadOne", 0, "org.freedesktop.appearance", "color-scheme").Store(&v)
	n, _ := v.Value().(uint32)
	return err == nil && n == 1
}
