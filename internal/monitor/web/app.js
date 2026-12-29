'use strict';
// The dashboard; its actions are in manage.js. Everything the server reports is inserted as text, never as HTML.
const es = document.documentElement.lang === 'es';
const T = es ? {
  signout: 'Salir', overview: 'Resumen', files: 'Proyectos', manage: 'Administrar', findings: 'Qué necesita atención', usage: 'Uso del servidor', range: 'Período', d7: '7 días', d30: '30 días',
  vulns: 'Vulnerabilidades', show: 'Mostrar', withfix: 'Con arreglo disponible', allvulns: 'Todas', where: 'De', everywhere: 'Todo', system: 'Sistema',
  apps: 'Proyectos', services: 'Servicios', databases: 'Bases de datos', disks: 'Discos', processes: 'Procesos con más memoria', security: 'Seguridad', ports: 'Puertos abiertos', versions: 'Versiones',
  critical: 'Crítico', warning: 'Aviso', info: 'Sugerencia', high: 'Alta', medium: 'Media', low: 'Baja', unknown: 'Sin dato', criticalV: 'Crítica',
  allgood: 'Todo en orden', nodata: 'Todavía no hay datos: el primero llega en un par de minutos', none: 'Nada que mostrar',
  cpu: 'CPU', mem: 'Memoria', swap: 'Swap', disk: 'Disco más lleno', load: 'Carga', net: 'Red', rx: 'Recibido', tx: 'Enviado', req: 'Peticiones web por minuto', all: 'Todas', err: 'Con error 5xx',
  uptime: 'encendido hace', stale: 'Datos de hace {0} min: revisa el servicio versa-monitor', offline: 'Sin conexión con el servidor',
  sev: 'Gravedad', id: 'Identificador', pkg: 'Paquete', installed: 'Instalado', fixed: 'Arreglado en', summary: 'Descripción', nofix: 'sin arreglo todavía',
  scanned: 'Revisado', scanning: 'La primera revisión está en curso (tarda unos minutos)', scanoff: 'La búsqueda de vulnerabilidades está desactivada', scanfail: 'La última revisión falló', counts: '{0} con arreglo, {1} sin arreglo publicado (sin contar el kernel)', more: 'Se muestran {0} de {1}',
  name: 'Nombre', release: 'Versión', deploy: 'Último deploy', backup: 'Último respaldo', off: 'no configurado', ok: 'correcto', failure: 'falló', state: 'Estado', memory: 'Memoria', restarts: 'Reinicios',
  engine: 'Motor', size: 'Tamaño', conns: 'Conexiones', used: 'Usado', free: 'Libre', process: 'Proceso', user: 'Usuario', port: 'Puerto', from: 'Accesible desde', internet: 'cualquier dirección', local: 'este servidor',
  firewall: 'Firewall', no: 'no', yes: 'sí', sshpass: 'SSH con contraseña', sshfail: 'Accesos SSH fallidos (24 h)', banned: 'IP bloqueadas ahora (fail2ban)', secup: 'Actualizaciones de seguridad pendientes', auto: 'Actualizaciones automáticas', cert: 'Certificado', until: 'hasta', reboot: 'Falta reiniciar', system2: 'Sistema', kernel: 'Kernel', items: 'puntos', ago: 'hace', table: 'Ver como tabla', time: 'Hora', down: 'caído', active: 'activo', inactive: 'detenido', attention: 'Por revisar',
} : {
  signout: 'Sign out', overview: 'Overview', files: 'Projects', manage: 'Manage', findings: 'What needs attention', usage: 'Server usage', range: 'Period', d7: '7 days', d30: '30 days',
  vulns: 'Vulnerabilities', show: 'Show', withfix: 'With a fix available', allvulns: 'All', where: 'In', everywhere: 'Everything', system: 'System',
  apps: 'Projects', services: 'Services', databases: 'Databases', disks: 'Disks', processes: 'Processes using the most memory', security: 'Security', ports: 'Open ports', versions: 'Versions',
  critical: 'Critical', warning: 'Warning', info: 'Suggestion', high: 'High', medium: 'Medium', low: 'Low', unknown: 'No data', criticalV: 'Critical',
  allgood: 'All good', nodata: 'No data yet: the first sample takes a couple of minutes', none: 'Nothing to show',
  cpu: 'CPU', mem: 'Memory', swap: 'Swap', disk: 'Fullest disk', load: 'Load', net: 'Network', rx: 'Received', tx: 'Sent', req: 'Web requests per minute', all: 'All', err: '5xx errors',
  uptime: 'up for', stale: 'Data from {0} min ago: check the versa-monitor service', offline: 'The server does not answer',
  sev: 'Severity', id: 'Identifier', pkg: 'Package', installed: 'Installed', fixed: 'Fixed in', summary: 'Description', nofix: 'no fix yet',
  scanned: 'Checked', scanning: 'The first check is running (it takes a few minutes)', scanoff: 'The vulnerability check is turned off', scanfail: 'The last check failed', counts: '{0} with a fix, {1} without a published fix (kernel not counted)', more: 'Showing {0} of {1}',
  name: 'Name', release: 'Release', deploy: 'Last deploy', backup: 'Last backup', off: 'not set up', ok: 'ok', failure: 'failed', state: 'State', memory: 'Memory', restarts: 'Restarts',
  engine: 'Engine', size: 'Size', conns: 'Connections', used: 'Used', free: 'Free', process: 'Process', user: 'User', port: 'Port', from: 'Reachable from', internet: 'any address', local: 'this server',
  firewall: 'Firewall', no: 'no', yes: 'yes', sshpass: 'SSH with a password', sshfail: 'Failed SSH logins (24 h)', banned: 'Addresses banned now (fail2ban)', secup: 'Security updates pending', auto: 'Automatic updates', cert: 'Certificate', until: 'until', reboot: 'Reboot needed', system2: 'System', kernel: 'Kernel', items: 'items', ago: 'ago', table: 'View as a table', time: 'Time', down: 'down', active: 'active', inactive: 'stopped', attention: 'To review',
};
const locale = es ? 'es' : 'en';
const $ = id => document.getElementById(id);
const fill = (s, ...a) => s.replace(/\{(\d)\}/g, (_, i) => a[i]);
const list = x => x || [];

function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) if (v !== null && v !== undefined) e.setAttribute(k, v);
  e.append(...kids.filter(k => k !== null && k !== undefined));
  return e;
}
function svg(tag, attrs = {}, text) {
  const e = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  if (text !== undefined) e.textContent = text;
  return e;
}
const num = (n, d = 0) => n.toLocaleString(locale, { maximumFractionDigits: d });
function bytes(n) {
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return num(n, n < 10 && i ? 1 : 0) + ' ' + u[i];
}
const mb = n => bytes(n * 1048576);
function span(s) {
  if (s < 3600) return Math.max(1, Math.round(s / 60)) + ' min';
  if (s < 172800) return Math.round(s / 3600) + ' h';
  return Math.round(s / 86400) + (es ? ' días' : ' days');
}
const known = t => t && !t.startsWith('0001');
const ago = t => es ? 'hace ' + span((Date.now() - Date.parse(t)) / 1000) : span((Date.now() - Date.parse(t)) / 1000) + ' ago';
const badge = (cls, text) => el('span', { class: 'badge ' + cls }, text);

// table(id, label, [[title, cellFn, class]], rows)
function table(target, label, cols, rows, big) {
  if (!rows.length) { target.replaceChildren(el('p', { class: 'muted' }, T.none)); return; }
  const body = rows.map(r => el('tr', {}, ...cols.map(([title, cell, cls], i) =>
    el(i ? 'td' : 'th', { class: cls, 'data-label': title, scope: i ? null : 'row' }, cell(r) ?? '—'))));
  target.replaceChildren(el('div', { class: 'wrap', tabindex: 0, role: 'region', 'aria-label': label },
    el('table', { class: big ? 'big' : null }, el('thead', {}, el('tr', {}, ...cols.map(([t, , c]) => el('th', { scope: 'col', class: c }, t)))), el('tbody', {}, ...body))));
}
function facts(target, rows) {
  target.replaceChildren(el('table', {}, el('tbody', {}, ...rows.map(([k, v]) => el('tr', {}, el('th', { scope: 'row' }, k), el('td', {}, v))))));
}
function meter(pct) {
  const s = svg('svg', { class: 'meter', preserveAspectRatio: 'none', viewBox: '0 0 100 8', 'aria-hidden': 'true' });
  s.append(svg('rect', { width: Math.min(100, pct), height: 8, rx: 0 }));
  return s;
}

let state = null;
let points = [];

function renderState() {
  const s = state.snapshot;
  $('host').textContent = s.host;
  document.title = s.host + ' · versaDeploy';
  $('about').textContent = [s.os_name, `${s.cpus} CPU`, mb(s.mem.total_mb) + ' RAM', `${T.uptime} ${span(s.uptime_s)}`].filter(Boolean).join(' · ');
  const old = (Date.now() - Date.parse(s.time)) / 60000;
  $('stale').hidden = old < 5;
  $('stale').textContent = fill(T.stale, Math.round(old));

  const last = points.at(-1);
  const memUsed = s.mem.total_mb - s.mem.available_mb;
  const disk = list(s.disks).reduce((a, b) => (b.used > a.used ? b : a), { used: 0, free_mb: 0, mount: '/' });
  const findings = list(state.findings);
  const urgent = findings.filter(f => f.level !== 'info').length;
  const tile = (label, value, note) => el('div', { class: 'tile' }, el('span', { class: 'muted' }, label), el('strong', {}, value), el('span', { class: 'muted' }, note));
  $('tiles').replaceChildren(
    tile(T.cpu, last ? num(last.c) + ' %' : '—', `${T.load} ${list(s.load).map(x => num(x, 2)).join(' / ')}`),
    tile(T.mem, num(100 * memUsed / s.mem.total_mb) + ' %', `${mb(memUsed)} / ${mb(s.mem.total_mb)}`),
    tile(T.disk, disk.used + ' %', `${disk.mount}: ${mb(disk.free_mb)} ${T.free.toLowerCase()}`),
    tile(T.attention, String(urgent), urgent ? el('a', { href: '#review' }, T.findings) : T.allgood),
  );

  $('findings').replaceChildren(...(findings.length ? findings.map(f =>
    el('li', {}, badge(f.level, T[f.level]), el('span', {}, f.title), el('span', { class: 'fix' }, f.fix))) : [el('li', {}, badge('good', T.allgood))]));

  const result = r => (r === 'success' ? badge('good', T.ok) : badge('critical', T.failure));
  table($('apps'), T.apps, [
    [T.name, a => a.name],
    [T.release, a => a.release || null],
    [T.deploy, a => known(a.deploy_time) ? el('span', {}, result(a.deploy_status), ' ' + ago(a.deploy_time)) : null],
    [T.backup, a => !a.has_backup ? T.off : known(a.backup_time) ? el('span', {}, result(a.backup_result), ` ${ago(a.backup_time)} (${bytes(a.backup_bytes)})`) : result('failure')],
  ], list(s.apps));
  table($('services'), T.services, [
    [T.name, u => u.name],
    [T.state, u => u.state === 'active' ? badge('good', T.active) : u.enabled ? badge('critical', T.down) : badge('', T.inactive)],
    [T.memory, u => u.mem_mb ? mb(u.mem_mb) : null, 'num'],
    [T.restarts, u => num(u.restarts), 'num'],
  ], list(s.units));
  const dbs = list(s.dbs).flatMap(d => list(d.databases).map(x => ({ ...x, d })));
  table($('databases'), T.databases, [
    [T.name, x => x.name],
    [T.engine, x => (x.d.engine === 'postgres' ? 'PostgreSQL ' : 'MySQL ') + x.d.version.split(' ')[0]],
    [T.conns, x => `${x.d.connections} / ${x.d.max_connections}`, 'num'],
    [T.size, x => bytes(x.bytes), 'num'],
  ], dbs.sort((a, b) => b.bytes - a.bytes));
  table($('disks'), T.disks, [
    [T.name, d => d.mount],
    [T.used, d => el('div', {}, `${d.used} %`, meter(d.used))],
    [T.free, d => mb(d.free_mb), 'num'],
    [T.size, d => mb(d.size_mb), 'num'],
  ], list(s.disks));
  table($('processes'), T.processes, [
    [T.process, p => p.name], [T.user, p => p.user], ['CPU', p => num(p.cpu, 1) + ' %', 'num'], [T.memory, p => mb(p.mem_mb), 'num'],
  ], list(s.top));
  table($('ports'), T.ports, [
    [T.port, p => String(p.port)], [T.process, p => p.process || null], [T.from, p => p.public ? T.internet : T.local],
  ], list(s.listen).toSorted((a, b) => (b.public - a.public) || a.port - b.port));
  facts($('security'), [
    [T.firewall, s.firewall || T.no],
    [T.sshpass, s.ssh_password ? T.yes : T.no],
    [T.sshfail, num(s.ssh_failed)],
    [T.banned, list(s.jails).length ? list(s.jails).map(j => `${j.name}: ${j.banned}`).join(', ') : '—'],
    [T.secup, String(new Set(list(s.upgrades).filter(u => u.security).map(u => u.pkg)).size)],
    [T.auto, s.auto_updates ? T.yes : T.no],
    [T.reboot, s.reboot ? T.yes : T.no],
    ...list(s.certs).map(c => [`${T.cert} ${c.name}`, `${T.until} ${new Date(c.expires).toLocaleDateString(locale)}`]),
  ]);
  const label = { php: 'PHP', node: 'Node.js' };
  facts($('versions'), [
    [T.system2, s.os_name || '—'], [T.kernel, s.kernel || '—'],
    ...list(s.runtimes).map(r => [label[r.name] || r.name, r.version]),
    ...list(s.dbs).filter(d => d.version).map(d => [d.engine === 'postgres' ? 'PostgreSQL' : 'MySQL/MariaDB', d.version]),
    ...(s.redis ? [['Redis', `${s.redis.version} · ${s.redis.used_mb} / ${s.redis.max_mb || '∞'} MB`]] : []),
    ['versa', state.version],
  ]);
  renderVulns();
}

function renderVulns() {
  const all = list(state.vulns);
  const sources = [...new Set(all.map(v => v.source))].sort((a, b) => (b === 'system') - (a === 'system') || a.localeCompare(b));
  const pick = $('vsource');
  const chosen = pick.value;
  pick.replaceChildren(el('option', { value: '' }, T.everywhere), ...sources.map(x => el('option', { value: x }, x === 'system' ? T.system : x)));
  pick.value = sources.includes(chosen) ? chosen : '';
  const fixed = all.filter(v => v.fixed).length;
  $('vnote').textContent = !state.scan ? T.scanoff : !known(state.scanned) ? (state.scan_error ? `${T.scanfail}: ${state.scan_error}` : T.scanning)
    : `${fill(T.counts, fixed, all.length - fixed)}. ${T.scanned} ${ago(state.scanned)} (osv.dev).` + (state.scan_error ? ` ${T.scanfail}: ${state.scan_error}` : '');
  const rows = all.filter(v => ($('vfix').value === 'all' || v.fixed) && (!pick.value || v.source === pick.value));
  const shown = rows.slice(0, 300);
  table($('vtable'), T.vulns, [
    [T.id, v => el('a', { href: v.url, target: '_blank', rel: 'noopener noreferrer' }, v.id)],
    [T.sev, v => badge(v.severity, v.severity === 'critical' ? T.criticalV : T[v.severity] || T.unknown)],
    [T.pkg, v => v.package + (v.source === 'system' ? '' : ` (${v.source})`)],
    [T.installed, v => v.installed || null],
    [T.fixed, v => v.fixed || T.nofix],
    [T.summary, v => v.summary || null],
  ], shown, true);
  if (rows.length > shown.length) $('vtable').append(el('p', { class: 'muted' }, fill(T.more, shown.length, rows.length)));
}

// Charts: one measure each; two series only when they share the unit.
const pct = v => num(v, 1) + ' %';
const CHARTS = [
  { title: T.cpu, max: 100, fmt: pct, series: [['c', T.cpu]] },
  { title: `${T.mem} · ${T.swap}`, max: 100, fmt: pct, series: [['m', T.mem], ['s', T.swap]] },
  { title: T.load, fmt: v => num(v, 2), series: [['l', T.load]] },
  { title: T.req, fmt: v => num(v), series: [['q', T.all], ['e', T.err]] },
  { title: T.net, fmt: v => bytes(v) + '/s', bytes: true, series: [['rx', T.rx], ['tx', T.tx]] },
  { title: T.disk, max: 100, fmt: pct, series: [['d', T.disk]] },
];

function niceMax(v, inBytes) {
  if (v <= 0) return inBytes ? 1024 : 1;
  const unit = inBytes ? 1024 ** Math.floor(Math.log(v) / Math.log(1024)) : 1;
  v /= unit;
  const p = 10 ** Math.floor(Math.log10(v));
  return unit * p * [1, 2, 4, 5, 10].find(m => m * p >= v);
}

function drawChart(card, c) {
  const W = card.clientWidth - 34, H = 180, L = 52, R = 10, Tp = 10, B = 22;
  const box = card.querySelector('.plot');
  if (points.length < 2) { box.replaceChildren(el('p', { class: 'muted' }, T.nodata)); return; }
  const t0 = points[0].t, t1 = points.at(-1).t;
  const max = c.max || niceMax(Math.max(...points.flatMap(p => c.series.map(([k]) => p[k]))), c.bytes);
  const x = t => L + (W - L - R) * (t - t0) / Math.max(1, t1 - t0);
  const y = v => H - B - (H - B - Tp) * Math.min(v, max) / max;
  const root = svg('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', tabindex: 0, 'aria-label': c.title });
  for (let i = 0; i <= 2; i++) {
    const v = max * i / 2;
    root.append(svg('line', { class: i ? 'gridline' : 'axisline', x1: L, x2: W - R, y1: y(v), y2: y(v) }));
    root.append(svg('text', { x: L - 6, y: y(v) + 4, 'text-anchor': 'end' }, c.fmt(v).replace(/[.,]0 %$/, ' %')));
  }
  const long = t1 - t0 > 90000;
  const when = t => new Date(t * 1000).toLocaleString(locale, long ? { day: 'numeric', month: 'short' } : { hour: '2-digit', minute: '2-digit' });
  for (const [f, a] of [[0, 'start'], [0.5, 'middle'], [1, 'end']]) {
    const t = t0 + (t1 - t0) * f;
    root.append(svg('text', { x: x(t), y: H - 5, 'text-anchor': a }, when(t)));
  }
  // a hole (monitor stopped, server off) isn't joined by a line
  const steps = points.slice(1).map((p, i) => p.t - points[i].t).sort((a, b) => a - b);
  const gap = 3 * steps[steps.length >> 1];
  c.series.forEach(([k], n) => {
    const runs = [[]];
    points.forEach((p, i) => { if (i && p.t - points[i - 1].t > gap) runs.push([]); runs.at(-1).push(p); });
    for (const run of runs) {
      const d = run.map((p, i) => `${i ? 'L' : 'M'}${x(p.t).toFixed(1)} ${y(p[k]).toFixed(1)}`).join('');
      if (c.series.length === 1) root.append(svg('path', { class: 'area1', d: `${d}L${x(run.at(-1).t)} ${y(0)}L${x(run[0].t)} ${y(0)}Z` }));
      root.append(svg('path', { class: `line${n + 1}`, d }));
    }
  });
  const cross = svg('g', { visibility: 'hidden' });
  root.append(cross);
  let at = points.length - 1;
  const show = i => {
    at = Math.max(0, Math.min(points.length - 1, i));
    const p = points[at];
    cross.replaceChildren(svg('line', { class: 'cross', x1: x(p.t), x2: x(p.t), y1: Tp, y2: H - B }),
      ...c.series.map(([k], n) => svg('circle', { class: `dot${n + 1}`, cx: x(p.t), cy: y(p[k]), r: 5 })));
    cross.setAttribute('visibility', 'visible');
    const tip = $('tip');
    tip.replaceChildren(el('p', { class: 'muted' }, new Date(p.t * 1000).toLocaleString(locale, { dateStyle: 'medium', timeStyle: 'short' })),
      ...c.series.map(([k, name], n) => el('p', {}, el('span', { class: `key k${n + 1}` }), el('strong', {}, c.fmt(p[k])), ' ' + name)));
    tip.hidden = false;
    const r = root.getBoundingClientRect(), px = r.left + x(p.t) * r.width / W;
    tip.style.left = Math.max(8, Math.min(innerWidth - tip.offsetWidth - 8, px + (px > innerWidth / 2 ? -tip.offsetWidth - 14 : 14))) + 'px';
    tip.style.top = Math.max(8, r.top + 8) + 'px';
  };
  const hide = () => { cross.setAttribute('visibility', 'hidden'); $('tip').hidden = true; };
  root.addEventListener('pointermove', e => {
    const r = root.getBoundingClientRect();
    const t = t0 + (t1 - t0) * ((e.clientX - r.left) * W / r.width - L) / (W - L - R);
    let best = 0;
    points.forEach((p, i) => { if (Math.abs(p.t - t) < Math.abs(points[best].t - t)) best = i; });
    show(best);
  });
  root.addEventListener('pointerleave', hide);
  root.addEventListener('focus', () => { if (root.matches(':focus-visible')) show(at); });
  root.addEventListener('blur', hide);
  root.addEventListener('keydown', e => {
    const step = { ArrowLeft: -1, ArrowRight: 1, PageUp: -10, PageDown: 10 }[e.key];
    if (step) { e.preventDefault(); show(at + step); }
    if (e.key === 'Escape') hide();
  });
  box.replaceChildren(root);
}

function chartCard(c) {
  const details = el('details', {}, el('summary', { class: 'muted' }, T.table), el('div'));
  details.addEventListener('toggle', () => { if (details.open) chartTable(details, c); });
  return el('div', { class: 'card chart' }, el('h3', {}, c.title),
    el('div', { class: 'legend' }, ...(c.series.length > 1 ? c.series.map(([, name], n) => el('span', {}, el('span', { class: `key k${n + 1}` }), name)) : [])),
    el('div', { class: 'plot' }), details);
}
function chartTable(details, c) {
  table(details.lastElementChild, c.title, [
    [T.time, p => new Date(p.t * 1000).toLocaleString(locale, { dateStyle: 'short', timeStyle: 'short' })],
    ...c.series.map(([k, name]) => [name, p => c.fmt(p[k]), 'num']),
  ], points.toReversed().slice(0, 200));
}
function drawCharts() {
  if ($('overview').hidden) return; // no width to measure
  const cards = $('charts').children;
  CHARTS.forEach((c, i) => {
    drawChart(cards[i], c);
    const d = cards[i].querySelector('details');
    if (d.open) chartTable(d, c);
  });
}

async function get(url) {
  const r = await fetch(url);
  if (r.status === 401) { location.href = '/login'; throw new Error('signed out'); }
  if (r.status === 503) return null;
  if (!r.ok) throw new Error(r.status);
  return r.json();
}
let busy = false;
async function refresh() {
  if (busy) return;
  busy = true;
  $('charts').classList.add('loading');
  try {
    const range = document.querySelector('input[name=range]:checked').value;
    [points, state] = await Promise.all([get('/api/history?range=' + range), get('/api/state')]);
    drawCharts();
    if (state) { renderState(); dispatchEvent(new Event('state')); } else { $('stale').hidden = false; $('stale').textContent = T.nodata; }
  } catch (e) {
    if (e.message !== 'signed out') { console.error(e); $('stale').hidden = false; $('stale').textContent = T.offline; }
  } finally {
    busy = false;
    $('charts').classList.remove('loading');
  }
}

// manage.js adds its own words
document.querySelectorAll('[data-t]').forEach(e => { if (T[e.dataset.t]) e.textContent = T[e.dataset.t]; });
$('charts').append(...CHARTS.map(chartCard));
$('ranges').addEventListener('change', refresh);
$('vfix').addEventListener('change', renderVulns);
$('vsource').addEventListener('change', renderVulns);
let resizing;
addEventListener('resize', () => { clearTimeout(resizing); resizing = setTimeout(drawCharts, 150); });
refresh();
setInterval(() => { if (!document.hidden) refresh(); }, 30000);
