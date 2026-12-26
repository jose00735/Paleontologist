'use strict';
const $ = id => document.getElementById(id);
const el = (tag, props = {}, ...inside) => { const e = Object.assign(document.createElement(tag), props); e.append(...inside); return e; };
const ask = async (what, more = {}) => {
  const r = await fetch('ask?q=' + encodeURIComponent(JSON.stringify({ do: what, ...more }))).then(r => r.json());
  if (r.error) throw new Error(r.error);
  return r.ok;
};
const size = n => { const u = ['bytes', 'KB', 'MB', 'GB', 'TB']; let i = 0; while (n >= 1024 && i < 4) { n /= 1024; i++; } return (i && n < 10 ? n.toFixed(1) : Math.round(n)) + ' ' + u[i]; };

let disk = null, part = null, folder = '', files = [], picked = new Set(), last = -1, mounts = [], found = false, copying = false, turn = 0;

function say(text, bad = false) { $('status').textContent = text; $('status').className = bad ? 'problem' : ''; }

// ---- All disks
async function home(problem = '') {
  disk = part = null;
  $('dig').hidden = true; $('home').hidden = false;
  $('home-problem').textContent = problem; $('home-problem').hidden = !problem;
  showRecent(await ask('recent'));
}
function showRecent(list) {
  $('recent').hidden = !list.length;
  $('recent-list').replaceChildren(...list.map(d => {
    const forget = el('button', { title: 'Remove from this list' }, icon('close', 16));
    forget.setAttribute('aria-label', 'Remove ' + d.name + ' from this list');
    forget.onclick = async e => { e.stopPropagation(); showRecent(await ask('forget', { disk: d.path })); };
    const row = el('div', { className: 'disk' + (d.missing ? ' missing' : ''), tabIndex: 0 }, icon('disk', 24), el('div', {}, el('b', { textContent: d.name }), el('small', { textContent: d.missing ? 'Not there now: ' + d.folder : d.folder })), forget);
    row.setAttribute('role', 'button');
    row.onclick = () => openDisk(d.path);
    row.onkeydown = e => { if (e.key === 'Enter' && e.target === row) openDisk(d.path); };
    return row;
  }));
}
async function openDisk(path) {
  path = path.trim();
  if (!path) return;
  $('home-problem').hidden = true;
  try {
    const d = await ask('open', { disk: path });
    disk = d;
    $('home').hidden = true; $('dig').hidden = false;
    $('disk-name').textContent = d.name;
    $('disk-about').textContent = size(d.size) + (d.description.match(/\((\w+)/) ? ', ' + d.description.match(/\((\w+)/)[1] : '');
    mounts = await ask('mounts');
    await choose(d.partitions.find(p => p.number === d.best) ?? null);
  } catch (e) { home(e.message); }
}
$('path-form').onsubmit = e => { e.preventDefault(); openDisk($('path').value); };
$('path').onkeydown = e => { if (e.key === 'Enter') { e.preventDefault(); openDisk($('path').value); } };
$('browse').onclick = async () => {
  if ($('path').value.trim()) return openDisk($('path').value);
  try { const p = await ask('pick-disk'); if (p) openDisk(p); } catch (e) { $('home-problem').textContent = e.message; $('home-problem').hidden = false; $('path').focus(); }
};
$('back').onclick = () => { $('path').value = ''; home(); };

// ---- The ground: one layer for each partition, thicker if it is bigger
const EARTH = [['#d8ab62', '#2b1d08'], ['#b87842', '#1f1003'], ['#8a4f35', '#fff4e6'], ['#5f3d3a', '#fdeee4'], ['#46424a', '#f2eef4'], ['#8d8b78', '#17170f'], ['#6b6f63', '#f7f8f2']];
const WAVES = ['M0 12V7Q30 0 62 5t62-1 62 3 52-3V12Z', 'M0 12V4Q34 9 70 4t70 2 98-3V12Z', 'M0 12V6Q24 2 54 6t60-2 66 3 58-4V12Z'];
function ground() {
  $('layers').replaceChildren(...disk.partitions.map((p, i) => {
    const b = el('button', { className: 'layer' + (p.readable ? '' : ' closed') + (part === p ? ' chosen' : '') });
    b.style.setProperty('--c', EARTH[i % EARTH.length][0]);
    b.style.setProperty('--t', EARTH[i % EARTH.length][1]);
    b.style.flexGrow = 1 + Math.max(0, Math.log2(p.size / 2 ** 27));
    const title = p.label || (p.fs === 'ntfs' && p.number === disk.best ? 'Windows files' : p.name || p.type || 'Partition ' + p.number);
    const about = size(p.size) + (p.fs && p.fs !== 'unknown' ? ', ' + p.fs : '') + (isMounted(p) ? ', mounted' : '');
    b.innerHTML = `<svg class="edge" viewBox="0 0 238 12" preserveAspectRatio="none"><path fill="${EARTH[i % EARTH.length][0]}" d="${WAVES[i % 3]}"/></svg><span class="marker"></span>`;
    b.append(el('div', {}, el('b', { textContent: title }), el('small', { textContent: about })));
    b.title = p.readable ? '' : p.problem;
    b.setAttribute('aria-pressed', part === p);
    b.onclick = () => p.readable ? choose(p) : say(p.problem.charAt(0).toUpperCase() + p.problem.slice(1) + '.', true);
    return b;
  }));
}
const isMounted = p => mounts.find(m => m.disk === disk.path && m.partition === p.number);
async function choose(p) {
  part = p;
  ground(); mountLine();
  if (p) return go('');
  files = []; show();
  $('files').replaceChildren(el('div', { className: 'empty', textContent: 'None of the partitions on this disk can be read. Click one to see why.' }));
  $('crumbs').replaceChildren();
}

// ---- Mounting
function mountLine() {
  const line = $('mount-line');
  if (!part) return line.replaceChildren();
  const m = isMounted(part);
  const button = (text, f, main) => { const b = el('button', { textContent: text, className: main ? 'main' : '' }); b.onclick = async () => { b.disabled = true; try { await f(); } catch (e) { say(e.message, true); } b.disabled = false; }; return b; };
  if (m) line.replaceChildren(el('span', { title: m.dir }, 'Mounted at ', el('b', { textContent: m.dir })), button('Show folder', () => ask('show', { path: m.dir })), button('Unmount', async () => { await ask('unmount', { path: m.dir }); await refreshMounts(); say('Unmounted.'); }));
  else line.replaceChildren(el('span', { textContent: 'Mount it to use these files from any program.' }), button('Mount as folder', async () => { const m = await ask('mount', { disk: disk.path, partition: part.number }); await refreshMounts(); say('Mounted. It stays there when you close this window.'); await ask('show', { path: m.dir }); }));
}
async function refreshMounts() { mounts = await ask('mounts'); if (disk) { ground(); mountLine(); } }

// ---- Files
async function go(to, select = '') {
  const t = ++turn;
  try {
    const list = await ask('list', { disk: disk.path, partition: part.number, path: to });
    if (t !== turn) return;
    folder = to; found = false; $('search').value = '';
    const by = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
    files = list.map(f => ({ ...f, path: (to ? to + '/' : '/') + f.name })).sort((a, b) => (b.kind === 'dir') - (a.kind === 'dir') || by.compare(a.name, b.name));
    picked = new Set(); last = -1;
    if (select) { const i = files.findIndex(f => f.name === select); if (i >= 0) { picked.add(i); last = i; } }
    crumbs(); show();
    say(count(files));
  } catch (e) { say(e.message, true); }
}
const count = l => { const d = l.filter(f => f.kind === 'dir').length, n = l.length - d; return [d && `${d} folder${d > 1 ? 's' : ''}`, n && `${n} file${n > 1 ? 's' : ''}`].filter(Boolean).join(', ') || 'Empty folder'; };
function crumbs() {
  const names = folder.split('/').filter(Boolean), out = [];
  const add = (text, to) => { const b = el('button', { textContent: text }); b.onclick = () => go(to); out.push(b); };
  add(part.label || 'Top', '');
  names.forEach((n, i) => { out.push(el('span', { textContent: '/' })); add(n, '/' + names.slice(0, i + 1).join('/')); });
  $('crumbs').replaceChildren(...out);
  $('up').disabled = !folder && !found;
}
let drawn = 0;
function row(f, i) {
  const pic = icon(f.kind, 20, f.kind === 'dir' ? 'main' : 'soft');
  const name = el('span', { className: 'name', title: f.path }, f.name);
  if (f.target) name.append(el('i', { textContent: '  to ' + f.target }));
  if (f.note) name.append(el('i', { textContent: '  ' + f.note }));
  if (found) name.append(el('i', { textContent: '  in ' + (f.path.slice(0, f.path.lastIndexOf('/')) || '/') }));
  const r = el('div', { className: 'row' + (picked.has(i) ? ' picked' : '') }, pic, name, el('span', { className: 'size', textContent: f.kind === 'file' ? size(f.size) : '' }), el('span', { className: 'time', textContent: f.time || '' }));
  r.setAttribute('role', 'option');
  r.setAttribute('aria-selected', picked.has(i));
  r.onmousedown = e => { if (e.button === 0) pick(i, e.ctrlKey, e.shiftKey); };
  r.ondblclick = () => enter(f);
  return r;
}
function more() { const next = files.slice(drawn, drawn + 200); $('files').append(...next.map((f, k) => row(f, drawn + k))); drawn += next.length; }
function show() {
  drawn = 0;
  $('files').replaceChildren();
  $('files').scrollTop = 0;
  if (files.length) more(); else $('files').append(el('div', { className: 'empty', textContent: found ? 'Nothing here has that name.' : 'This folder is empty.' }));
  while (last >= drawn && drawn < files.length) more();
  if (last >= 0) seen(last);
  actions();
}
$('files').onscroll = () => { const f = $('files'); if (drawn < files.length && f.scrollTop + f.clientHeight > f.scrollHeight - 400) more(); };
function seen(i) { const f = $('files'), r = f.children[i]; if (!r) return; const top = r.offsetTop - f.offsetTop; if (top < f.scrollTop) f.scrollTop = top; else if (top + 34 > f.scrollTop + f.clientHeight) f.scrollTop = top + 34 - f.clientHeight; }
function pick(i, add, range) {
  if (range && last >= 0) { if (!add) picked.clear(); for (let k = Math.min(i, last); k <= Math.max(i, last); k++) picked.add(k); }
  else if (add) { picked.has(i) ? picked.delete(i) : picked.add(i); last = i; }
  else { picked = new Set([i]); last = i; }
  [...$('files').children].forEach((r, k) => { r.classList.toggle('picked', picked.has(k)); r.setAttribute('aria-selected', picked.has(k)); });
  actions();
}
function actions() {
  $('copy').hidden = copying || !part || !files.length;
  $('copy').textContent = picked.size ? `Copy ${picked.size === 1 ? '1 item' : picked.size + ' items'} out` : 'Copy this folder out';
  $('stop').hidden = !copying;
}
async function enter(f) {
  if (f.kind === 'dir' || f.kind === 'link') return go(f.path);
  if (f.kind !== 'file') return;
  if (f.size > 200 * 1024 * 1024) return say(f.name + ' is big. Copy it out, or mount the disk and open it from there.');
  say('Opening ' + f.name);
  try { await ask('look', { disk: disk.path, partition: part.number, path: f.path }); say('Opened a copy of ' + f.name + '.'); } catch (e) { say(e.message, true); }
}
function goUp() {
  if (!disk) return;
  if (found) return go(folder);
  if (folder) go(folder.slice(0, folder.lastIndexOf('/')), folder.slice(folder.lastIndexOf('/') + 1));
}
$('up').onclick = goUp;

let typing = 0;
$('search').oninput = () => {
  clearTimeout(typing);
  typing = setTimeout(async () => {
    const text = $('search').value.trim();
    if (!text) return found ? go(folder) : undefined;
    const t = ++turn;
    say('Searching');
    try {
      const r = await ask('find', { disk: disk.path, partition: part.number, path: folder, text });
      if (t !== turn) return;
      files = r.found.map(f => ({ ...f, name: f.path.slice(f.path.lastIndexOf('/') + 1) }));
      found = true; picked = new Set(); last = -1;
      $('up').disabled = false;
      show();
      say(r.more ? `The first ${files.length} matches. Type more to narrow it down.` : files.length === 1 ? '1 match' : files.length + ' matches');
    } catch (e) { if (t === turn) say(e.message, true); }
  }, 350);
};

// ---- Copying out
$('copy').onclick = async () => {
  let to;
  try { to = await ask('pick-folder'); } catch (e) { return say(e.message, true); }
  if (!to) return;
  const paths = picked.size ? [...picked].sort((a, b) => a - b).map(i => files[i].path) : [folder || '/'];
  copying = true; actions(); say('Copying');
  try {
    const r = await ask('copy', { disk: disk.path, partition: part.number, paths, to });
    const what = `${r.files} file${r.files === 1 ? '' : 's'}, ${size(r.bytes)}`;
    if (r.stopped) say(`Stopped after ${what}.`);
    else if (r.failed) say(`Copied ${what} to ${to}. ${r.failed} could not be read, for example ${r.problems[0]}`, true);
    else say(`Copied ${what} to ${to}` + (r.skipped ? `. Left out ${r.skipped} links and special files.` : ''));
  } catch (e) { say(e.message, true); }
  copying = false; actions();
};
$('stop').onclick = () => ask('stop');
function news(n) { if (n.news === 'copy' && copying) say(`Copying: ${n.files} files, ${size(n.bytes)}` + (n.name ? ', ' + n.name : '')); }

// ---- Keys
$('files').onkeydown = e => {
  if (e.key === 'Enter' && last >= 0) return enter(files[last]);
  if (e.key === 'Backspace') return goUp();
  if (e.ctrlKey && e.key === 'a') { e.preventDefault(); picked = new Set(files.keys()); while (drawn < files.length) more(); return pick(last < 0 ? 0 : last, true, true); }
  const page = Math.max(1, Math.floor($('files').clientHeight / 30) - 1);
  const to = { ArrowDown: last + 1, ArrowUp: last - 1, PageDown: last + page, PageUp: last - page, Home: 0, End: files.length - 1 }[e.key];
  if (to === undefined || !files.length) return;
  e.preventDefault();
  const i = Math.max(0, Math.min(files.length - 1, to));
  while (i >= drawn && drawn < files.length) more();
  if (e.shiftKey && last >= 0) { const from = last; pick(i, true, true); last = i; if (from < 0) last = i; } else pick(i);
  seen(i);
};
document.onkeydown = e => {
  if (e.key === 'Escape' && disk && $('search').value) { $('search').value = ''; go(folder); }
  if (e.ctrlKey && e.key === 'f' && disk) { e.preventDefault(); $('search').focus(); }
};

(async () => {
  document.documentElement.classList.toggle('dark', await ask('theme').catch(() => false));
  $('up').append(icon('up', 20, 'ink'));
  const start = await fetch('start').then(r => r.json());
  if (start.disk) openDisk(start.disk); else home();
  // Mounting from a terminal shows here too
  setInterval(() => { if (disk) ask('mounts').then(m => { if (JSON.stringify(m) !== JSON.stringify(mounts)) refreshMounts(); }).catch(() => {}); }, 3000);
})();
