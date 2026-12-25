'use strict';
const $ = id => document.getElementById(id);
const SVG = 'http://www.w3.org/2000/svg';
const MAX_ROWS = 500, MAX_LOGS = 5000;
const state = { snap: null, points: [], access: [], system: [], alerts: [], range: '15m', table: false, tab: 'overview', accessFilter: '', logsFilter: '' };
let stream = null, dirty = new Set();

// Todo el texto entra con textContent: usuarios y mensajes de log no son de fiar.
function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') n.className = v; else n.setAttribute(k, v);
  }
  n.append(...kids.filter(k => k != null));
  return n;
}
function svg(tag, attrs, text) {
  const n = document.createElementNS(SVG, tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
  if (text != null) n.textContent = text;
  return n;
}
const num = (v, d = 1) => v.toLocaleString('es', { minimumFractionDigits: d, maximumFractionDigits: d });
function bytes(b) {
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']; let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return num(b, i === 0 || b >= 100 ? 0 : 1) + ' ' + u[i];
}
const speed = b => bytes(b) + '/s', percent = v => num(v) + ' %';
const when = ms => new Date(ms).toLocaleString('es', { ...(new Date(ms).getFullYear() !== new Date().getFullYear() && { year: 'numeric' }), day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' });
const clock = (ms, secs) => new Date(ms).toLocaleTimeString('es', { hour: '2-digit', minute: '2-digit', ...(secs && { second: '2-digit' }) });
function uptime(s) {
  const d = Math.floor(s / 86400), h = Math.floor(s / 3600) % 24, m = Math.floor(s / 60) % 60;
  return d ? `${d} d ${h} h` : `${h} h ${m} min`;
}

async function api(path, opts) {
  const r = await fetch('/api/' + path, opts);
  if (r.status === 401 && path !== 'login') { showLogin(); throw new Error('sesión caducada'); }
  if (!r.ok) throw new Error((await r.text()).trim() || 'Error ' + r.status);
  return r.status === 204 ? null : r.json();
}

/* ---- Sesión ---- */
function showLogin() {
  if (stream) { stream.close(); stream = null; }
  $('app').hidden = true; $('login').hidden = false; $('password').focus();
}
$('login').addEventListener('submit', async e => {
  e.preventDefault();
  $('login-error').textContent = '';
  try {
    await api('login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password: $('password').value }) });
    $('password').value = '';
    await start();
  } catch (err) { $('login-error').textContent = err.message; }
});
$('logout').addEventListener('click', async () => { try { await api('logout', { method: 'POST' }); } finally { showLogin(); } });

async function loadAll() {
  const [snap, points, access, system, alerts] = await Promise.all([api('snapshot'), api('history?range=' + state.range),
    api('logs?kind=access&limit=' + MAX_LOGS), api('logs?kind=system&limit=' + MAX_LOGS), api('alerts')]);
  Object.assign(state, { snap, points, access, system, alerts });
  mark('snap', 'charts', 'access', 'logs', 'alerts');
}
async function start() {
  await loadAll();
  $('login').hidden = true; $('app').hidden = false;
  if (stream) stream.close();
  stream = new EventSource('/api/stream');
  let opened = false;
  stream.onopen = () => {
    live(true);
    if (opened) loadAll().catch(() => {}); // recupera lo perdido durante el corte
    opened = true;
  };
  stream.onerror = () => {
    live(false);
    // EventSource no reintenta tras un 401 u otro error HTTP.
    if (stream && stream.readyState === EventSource.CLOSED) setTimeout(() => { if (!$('app').hidden) start().catch(() => {}); }, 3000);
  };
  stream.addEventListener('snapshot', e => {
    const s = state.snap = JSON.parse(e.data), m = s.metrics;
    if (state.range !== '24h') {
      state.points.push({ t: m.time, cpu: m.cpu, mem: m.mem_pct, rx: m.net_rx, tx: m.net_tx, rd: m.disk_read, wr: m.disk_write });
      const min = m.time - (state.range === '1h' ? 3600e3 : 900e3);
      while (state.points.length && state.points[0].t < min) state.points.shift();
      mark('charts');
    }
    mark('snap');
  });
  stream.addEventListener('log', e => {
    const l = JSON.parse(e.data), list = l.kind === 'access' ? state.access : state.system;
    if (list.some(x => x.id === l.id)) return;
    list.push(l); if (list.length > MAX_LOGS) list.shift();
    mark(l.kind === 'access' ? 'access' : 'logs');
  });
  stream.addEventListener('alert', e => {
    const a = JSON.parse(e.data), i = state.alerts.findIndex(x => x.id === a.id);
    if (i >= 0) state.alerts[i] = a; else state.alerts.push(a);
    mark('alerts');
  });
}
function live(on) { $('live').textContent = on ? 'En vivo' : 'Sin conexión'; $('live').classList.toggle('off', !on); }
setInterval(() => { if (stream && state.range === '24h') loadHistory(); }, 60000);

/* ---- Render agrupado: como mucho una vez por fotograma ---- */
const renders = { snap: renderSnap, charts: renderCharts, access: renderAccess, logs: renderLogs, alerts: renderAlerts };
function mark(...keys) {
  if (!dirty.size) requestAnimationFrame(() => { const d = [...dirty]; dirty.clear(); d.forEach(k => renders[k]()); });
  keys.forEach(k => dirty.add(k));
}

const severity = p => p >= 90 ? 'critical' : p >= 75 ? 'warning' : '';
function meter(p) {
  const i = el('i'); i.style.width = Math.min(100, p) + '%';
  return el('div', { class: 'meter ' + severity(p) }, i);
}
function tile(label, value, sub, pct) {
  return el('div', { class: 'card' }, el('div', { class: 'tile-label' }, label), el('div', { class: 'tile-value' }, value),
    pct == null ? null : meter(pct), el('div', { class: 'tile-sub' }, sub));
}
function table(node, heads, rows, empty) {
  if (!rows.length) { node.replaceChildren(el('tbody', {}, el('tr', {}, el('td', { class: 'empty' }, empty)))); return; }
  node.replaceChildren(el('thead', {}, el('tr', {}, ...heads.map(h => el('th', h.startsWith('>') ? { class: 'num' } : {}, h.replace('>', ''))))),
    el('tbody', {}, ...rows.map(r => el('tr', {}, ...r))));
}
const td = (v, cls) => el('td', cls ? { class: cls } : {}, v);
const tag = (cls, text) => el('span', { class: 'tag ' + cls }, text);
const list = (items, empty) => items.length ? items : [el('div', { class: 'empty' }, empty)];

function renderSnap() {
  const s = state.snap, m = s.metrics;
  document.title = s.host.name + ' · srvmon';
  $('host').textContent = s.host.name;
  $('host-info').textContent = [s.host.os, s.host.cpu, 'activo ' + uptime(m.uptime)].filter(Boolean).join(' · ');
  $('warnings').replaceChildren(...s.warnings.map(w => el('div', { class: 'banner' }, '⚠ ' + w)));
  $('tiles').replaceChildren(
    tile('CPU', percent(m.cpu), m.load ? 'Carga ' + m.load.map(x => num(x, 2)).join(' · ') : s.host.cores + ' núcleos', m.cpu),
    tile('Memoria', percent(m.mem_pct), `${bytes(m.mem_used)} de ${bytes(m.mem_total)}`, m.mem_pct),
    tile('Red', '↓ ' + speed(m.net_rx), '↑ ' + speed(m.net_tx)),
    tile('Accesos 24 h', String(s.access.success), 'correctos'),
    tile('Fallos 24 h', String(s.access.failures), 'intentos de acceso rechazados'));
  $('disks').replaceChildren(...list(m.disks.map(d => el('div', { class: 'item' },
    el('div', { class: 'between' }, el('span', {}, d.mount), el('span', { class: 'muted' }, `${percent(d.pct)} · ${bytes(d.used)} de ${bytes(d.total)}`)), meter(d.pct))), 'Sin discos'));
  $('sessions').replaceChildren(...list(s.sessions.map(u => el('div', { class: 'item between' }, el('strong', {}, u.user),
    el('span', { class: 'muted' }, [u.from, u.tty, u.state, u.since ? 'desde ' + when(u.since) : ''].filter(Boolean).join(' · ')))), 'Nadie conectado'));
  $('services-wrap').hidden = !s.services.length;
  $('services').replaceChildren(...s.services.map(v => el('div', { class: 'item between' }, el('span', {}, v.name), tag(v.up ? 'good' : 'critical', (v.up ? '✓ ' : '✗ ') + v.state))));
  $('phones-wrap').hidden = !s.phones.length;
  $('phones').replaceChildren(...s.phones.map(p => el('div', { class: 'item between' }, el('span', {}, p.name), tag(p.ok ? 'good' : 'warning', (p.ok ? '✓ ' : '⚠ ') + p.state))));
  table($('procs'), ['Proceso', 'Usuario', '>PID', '>CPU (del total)', '>Memoria'],
    m.procs.map(p => [td(p.name), td(p.user), td(String(p.pid), 'num'), td(percent(p.cpu), 'num'), td(bytes(p.mem), 'num')]), 'Sin datos');
  $('top-ips-wrap').hidden = !s.access.top_ips.length;
  const top = Math.max(1, ...s.access.top_ips.map(i => i.count));
  $('top-ips').replaceChildren(...s.access.top_ips.map(i => {
    const bar = el('i'); bar.style.width = i.count / top * 100 + '%';
    return el('div', { class: 'item' }, el('div', { class: 'between' }, el('strong', {}, i.ip),
      el('span', { class: 'muted' }, `${i.count} fallos · último usuario: ${i.user || '—'} · ${when(i.last)}`)), el('div', { class: 'meter' }, bar));
  }));
}

/* ---- Gráficas ---- */
const charts = [
  { title: 'CPU', series: [['cpu', 'CPU', '--s1']], max: 100, fmt: percent },
  { title: 'Memoria', series: [['mem', 'Memoria', '--s1']], max: 100, fmt: percent },
  { title: 'Red', series: [['rx', 'Recibido', '--s1'], ['tx', 'Enviado', '--s2']], fmt: speed },
  { title: 'Disco', series: [['rd', 'Lectura', '--s1'], ['wr', 'Escritura', '--s2']], fmt: speed },
];
for (const c of charts) {
  c.plot = el('div', { class: 'chart' });
  c.svg = c.plot.appendChild(svg('svg', { role: 'img', tabindex: '0', 'aria-label': 'Evolución de ' + c.title }));
  const head = el('div', { class: 'between' }, el('h2', {}, c.title));
  if (c.series.length > 1) head.append(el('div', { class: 'legend' }, ...c.series.map(s => el('span', {}, key(s[2]), s[1]))));
  $('charts').append(el('div', { class: 'card' }, head, c.plot));
  c.svg.addEventListener('pointermove', e => { c.hover = e.clientX - c.svg.getBoundingClientRect().left; hover(c); });
  c.svg.addEventListener('pointerleave', () => { c.hover = null; hover(c); });
  c.svg.addEventListener('focus', () => { if (c.hover == null) { c.hover = 1e9; hover(c); } });
  c.svg.addEventListener('blur', () => { c.hover = null; hover(c); });
  c.svg.addEventListener('keydown', e => {
    const d = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
    if (!d || !c.x || !state.points.length) return;
    e.preventDefault();
    const i = Math.max(0, Math.min(state.points.length - 1, nearest(c) + d * Math.max(1, Math.round(state.points.length / 60))));
    c.hover = c.x(state.points[i].t); hover(c);
  });
}
function key(color) { const k = el('i', { class: 'key' }); k.style.background = `var(${color})`; return k; }
function niceMax(v) { // potencias de 1024 para que las etiquetas sean redondas
  if (v < 1024) return 1024;
  const base = 1024 ** Math.floor(Math.log(v) / Math.log(1024));
  for (const m of [1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024]) if (v <= m * base) return m * base;
  return v;
}
const ML = 66, MR = 10, MT = 8, MB = 22, H = 190;
function renderCharts() {
  if (state.tab !== 'overview') return;
  $('charts').hidden = state.table; $('chart-table').hidden = !state.table;
  if (state.table) return renderTable();
  const p = state.points;
  for (const c of charts) {
    const W = c.svg.clientWidth || 500;
    c.svg.setAttribute('viewBox', `0 0 ${W} ${H}`);
    c.svg.replaceChildren();
    if (p.length < 2) { c.svg.append(svg('text', { x: ML, y: H / 2 }, 'Reuniendo datos…')); c.x = null; continue; }
    const t0 = p[0].t, t1 = p[p.length - 1].t;
    let peak = 0; // sin spread: hay miles de puntos
    for (const q of p) for (const s of c.series) peak = Math.max(peak, q[s[0]]);
    const max = c.max || niceMax(peak);
    c.x = t => ML + (t - t0) / (t1 - t0) * (W - ML - MR);
    c.y = v => MT + (1 - Math.min(v, max) / max) * (H - MT - MB);
    for (const f of [0, .5, 1]) {
      const y = c.y(max * f);
      c.svg.append(svg('line', { x1: ML, x2: W - MR, y1: y, y2: y, stroke: f ? 'var(--grid)' : 'var(--axis)' }),
        svg('text', { x: ML - 8, y: y + 4, 'text-anchor': 'end' }, c.max ? max * f + ' %' : speed(max * f)));
    }
    const secs = t1 - t0 < 300e3;
    [[t0, 'start'], [(t0 + t1) / 2, 'middle'], [t1, 'end']].forEach(([t, a]) =>
      c.svg.append(svg('text', { x: c.x(t), y: H - 5, 'text-anchor': a }, clock(t, secs))));
    const step = (t1 - t0) / (p.length - 1);
    for (const s of c.series) {
      let d = '';
      p.forEach((q, i) => {
        const gap = i === 0 || q.t - p[i - 1].t > Math.max(step * 4, 15000); // no unir huecos sin datos
        d += (gap ? 'M' : 'L') + c.x(q.t).toFixed(1) + ' ' + c.y(q[s[0]]).toFixed(1);
      });
      c.svg.append(svg('path', { d, fill: 'none', stroke: `var(${s[2]})`, 'stroke-width': 2, 'stroke-linejoin': 'round' }));
    }
    c.cross = c.svg.appendChild(svg('g', {}));
    if (c.hover != null) hover(c);
  }
}
function nearest(c) {
  let best = 0;
  state.points.forEach((q, i) => { if (Math.abs(c.x(q.t) - c.hover) < Math.abs(c.x(state.points[best].t) - c.hover)) best = i; });
  return best;
}
function hover(c) {
  const tip = $('tooltip');
  if (c.cross) c.cross.replaceChildren();
  if (c.hover == null || !c.x || !state.points.length) { tip.hidden = true; return; }
  const q = state.points[nearest(c)], x = c.x(q.t);
  c.cross.append(svg('line', { x1: x, x2: x, y1: MT, y2: H - MB, stroke: 'var(--axis)' }),
    ...c.series.map(s => svg('circle', { cx: x, cy: c.y(q[s[0]]), r: 4, fill: `var(${s[2]})`, stroke: 'var(--surface)', 'stroke-width': 2 })));
  tip.replaceChildren(el('div', { class: 'muted' }, when(q.t)),
    ...c.series.map(s => el('div', {}, key(s[2]), el('strong', {}, c.fmt(q[s[0]])), ' ', el('span', { class: 'muted' }, s[1]))));
  tip.hidden = false;
  const r = c.svg.getBoundingClientRect(), left = r.left + x + 14;
  tip.style.left = (left + tip.offsetWidth > innerWidth - 8 ? r.left + x - tip.offsetWidth - 14 : left) + 'px';
  tip.style.top = r.top + 14 + 'px';
}
function renderTable() {
  const n = Math.max(1, Math.ceil(state.points.length / 60)), t = el('table');
  const rows = state.points.filter((_, i) => (state.points.length - 1 - i) % n === 0).reverse();
  table(t, ['Hora', '>CPU', '>Memoria', '>Recibido', '>Enviado', '>Lectura', '>Escritura'], rows.map(q => [td(when(q.t), 'time'),
    td(percent(q.cpu), 'num'), td(percent(q.mem), 'num'), ...['rx', 'tx', 'rd', 'wr'].map(k => td(speed(q[k]), 'num'))]), 'Reuniendo datos…');
  $('chart-table').replaceChildren(t);
}
async function loadHistory() {
  const want = state.range;
  try { const p = await api('history?range=' + want); if (want === state.range) { state.points = p; mark('charts'); } } catch { /* se reintenta */ }
}

/* ---- Tablas de eventos ---- */
const actions = { login: ['good', '✓ Acceso'], failure: ['critical', '✗ Fallo'], logout: ['info', '← Salida'], privilege: ['warning', '# Privilegios'], account: ['warning', '! Cuenta'] };
const levels = { info: ['info', 'ℹ Info'], warning: ['warning', '⚠ Aviso'], error: ['critical', '✗ Error'], critical: ['critical', '✗ Crítico'] };
function newest(items, test) {
  const out = [];
  for (let i = items.length - 1; i >= 0 && out.length < MAX_ROWS; i--) if (test(items[i])) out.push(items[i]);
  return out;
}
function renderAccess() {
  if (state.tab !== 'access') return;
  const q = $('access-search').value.trim().toLowerCase();
  const rows = newest(state.access, l => (!state.accessFilter || l.access.action === state.accessFilter) &&
    (!q || `${l.access.user} ${l.access.ip} ${l.message}`.toLowerCase().includes(q)));
  table($('access-table'), ['Fecha', 'Evento', 'Servicio', 'Usuario', 'IP', 'Detalle'], rows.map(l => [td(when(l.time), 'time'),
    td(tag(...actions[l.access.action])), td(l.access.service, 'nowrap'), td(l.access.user || '—'), td(l.access.ip || '—', 'nowrap'), td(l.message, 'msg')]), 'No hay accesos que coincidan');
}
function renderLogs() {
  if (state.tab !== 'logs') return;
  const q = $('logs-search').value.trim().toLowerCase();
  const rows = newest(state.system, l => (!state.logsFilter || l.level === 'error' || l.level === 'critical') &&
    (!q || `${l.source} ${l.message}`.toLowerCase().includes(q)));
  table($('logs-table'), ['Fecha', 'Gravedad', 'Origen', 'Mensaje'], rows.map(l => [td(when(l.time), 'time'), td(tag(...levels[l.level])), td(l.source, 'nowrap'), td(l.message, 'msg')]), 'No hay logs que coincidan');
}
function renderAlerts() {
  const act = state.alerts.filter(a => a.state === 'active').reverse();
  $('active-alerts').replaceChildren(...act.slice(0, 5).map(a => el('div', { class: 'banner ' + a.level }, el('strong', {}, `${levels[a.level][1]}: ${a.title}. `), a.message)),
    ...(act.length > 5 ? [el('div', { class: 'banner' }, `Y ${act.length - 5} alertas activas más`)] : []));
  document.querySelector('[data-tab=alerts]').textContent = act.length ? `Alertas (${act.length})` : 'Alertas';
  if (state.tab !== 'alerts') return;
  const st = { active: ['critical', '● Activa'], resolved: ['good', '✓ Resuelta'], event: ['info', 'Evento'] };
  table($('alerts-table'), ['Fecha', 'Gravedad', 'Estado', 'Alerta', 'Detalle'], newest(state.alerts, () => true).map(a => [td(when(a.start), 'time'), td(tag(...levels[a.level])),
    td(tag(...st[a.state])), td(a.title, 'nowrap'), td(a.message + (a.end ? ` (hasta ${when(a.end)})` : ''), 'msg')]), 'No ha habido alertas');
}

/* ---- Controles ---- */
function selectTab(name) {
  state.tab = name; $('tooltip').hidden = true;
  document.querySelectorAll('#tabs button').forEach(b => {
    const on = b.dataset.tab === name;
    b.setAttribute('aria-selected', on); $('tab-' + b.dataset.tab).hidden = !on;
  });
  if (state.snap) mark('charts', 'access', 'logs', 'alerts');
}
$('tabs').addEventListener('click', e => { if (e.target.dataset.tab) selectTab(e.target.dataset.tab); });
function segment(id, get, set) {
  const paint = () => $(id).querySelectorAll('button').forEach(b => b.setAttribute('aria-pressed', b.dataset.v === get()));
  $(id).addEventListener('click', e => { if (e.target.dataset.v != null) { set(e.target.dataset.v); paint(); } });
  paint();
}
segment('range', () => state.range, v => { state.range = v; loadHistory(); });
segment('access-filter', () => state.accessFilter, v => { state.accessFilter = v; mark('access'); });
segment('logs-filter', () => state.logsFilter, v => { state.logsFilter = v; mark('logs'); });
$('access-search').addEventListener('input', () => mark('access'));
$('logs-search').addEventListener('input', () => mark('logs'));
$('table-toggle').addEventListener('click', e => { state.table = !state.table; e.target.setAttribute('aria-pressed', state.table); mark('charts'); });
addEventListener('resize', () => { if (state.snap) mark('charts'); });
selectTab('overview');
start().catch(() => showLogin());
