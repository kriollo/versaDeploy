'use strict';
// Administration: services, updates, installs, and the projects' files. The server asks for
// the password again before the first action (error "locked").
Object.assign(T, es ? {
  password: 'Clave', cancel: 'Cancelar', close: 'Cerrar', save: 'Guardar', project: 'Proyecto', upload: 'Subir archivo', backupnow: 'Respaldar la base ahora',
  server: 'Servidor', upsec: 'Instalar actualizaciones de seguridad', upall: 'Actualizar todo', testalert: 'Enviar alerta de prueba', rebootnow: 'Reiniciar el servidor',
  installtitle: 'Instalar', tool: 'Herramienta', pkgname: 'Paquete del sistema', install: 'Instalar', installnote: 'PHP, el servidor web y la base de datos de un proyecto se instalan desde su deploy.yml con «versa provision».',
  jobs: 'Tareas', activity: 'Actividad', unlockT: 'Confirma tu clave', unlockP: 'Para administrar el servidor. Dura 15 minutos sin uso.', unlock: 'Continuar',
  start: 'Iniciar', stop: 'Detener', restart: 'Reiniciar', reload: 'Recargar', logs: 'Registros', actions: 'Acciones',
  running: 'en curso', okS: 'lista', failedS: 'falló', task: 'Tarea', when: 'Cuándo', what: 'Acción', ip: 'Desde', result: 'Resultado',
  confirmStop: '¿Detener {0}?', stopP: 'Lo que dependa de este servicio dejará de funcionar.', confirmRestart: '¿Reiniciar {0}?', restartP: 'Habrá un corte de unos segundos.',
  confirmReboot: '¿Reiniciar el servidor?', rebootP: 'Todos los sitios quedarán fuera de línea un par de minutos.', rebooting: 'Reiniciando: esta página volverá en un par de minutos',
  confirmUp: '¿Actualizar los paquetes?', upP: 'Algunos servicios pueden reiniciarse durante la actualización. El servidor no se reinicia.', confirmInstall: '¿Instalar {0}?', installP: 'Se instala como root desde los repositorios del servidor.',
  confirmDelete: '¿Borrar {0}?', deleteP: 'No se puede deshacer.', del: 'Borrar', download: 'Descargar', confirmOver: '¿Reemplazar {0}?', overP: 'Ya existe un archivo con ese nombre.', replace: 'Reemplazar',
  confirmLeave: '¿Descartar los cambios?', leaveP: 'El archivo tiene cambios sin guardar.', discard: 'Descartar',
  name2: 'Nombre', size2: 'Tamaño', modified: 'Modificado', perms: 'Permisos', up: 'Subir un nivel', saved: 'Guardado', dirty: 'Sin guardar (Ctrl+S guarda)', editing: 'Los cambios valen de inmediato.',
  editRelease: 'Este archivo es de la versión publicada: el próximo deploy lo reemplaza. Lo permanente va en shared/ o en tu repositorio.', doneT: 'Listo', sent: 'Alerta enviada', backupStarted: 'Respaldo iniciado',
  pendingSec: 'Actualizaciones pendientes: {0} de seguridad y {1} de otro tipo', upToDate: 'Todo actualizado', noProjects: 'Ningún proyecto registrado',
  appdir: 'Aplicación', shareddir: 'Compartidos', historydir: 'Historial de deploys', backupsdir: 'Respaldos', rootdir: 'Raíz',
  tools: { redis: 'Redis', fail2ban: 'Fail2ban (bloquea ataques)', ufw: 'Firewall UFW', updates: 'Actualizaciones de seguridad automáticas', system: 'Swap y ajustes del sistema', python: 'Python 3', node: 'Node.js' },
  errors: { wrong: 'Clave incorrecta', too_many: 'Demasiados intentos: espera 15 minutos', busy: 'Ya hay una tarea en curso', changed: 'El archivo cambió en el servidor desde que lo abriste: ciérralo y ábrelo de nuevo', exists: 'Ya existe', missing: 'No existe', denied: 'El usuario del proyecto no tiene permiso', outside: 'Ese enlace sale de la carpeta del proyecto', too_large: 'Es demasiado grande', binary: 'No es un archivo de texto: descárgalo', not_file: 'Solo se puede con archivos normales', root_owned: 'Falta el usuario del proyecto: actualiza el monitor con «versa provision <entorno> --only monitor»', root_user: 'Este proyecto se despliega como root: sus archivos no se abren desde aquí', no_alerts: 'No hay alertas configuradas: agrega provision.alerts y notifications en deploy.yml', unavailable: 'El servicio versa-monitor no responde', failed: 'Falló', bad_request: 'Dato no válido' },
  verbs: { unlock: 'Clave confirmada', reboot: 'Reinicio del servidor', backup: 'Respaldo', 'test-alert': 'Alerta de prueba', read: 'Archivo abierto', write: 'Archivo editado', upload: 'Archivo subido', delete: 'Archivo borrado', download: 'Archivo descargado', start: 'Iniciar servicio', stop: 'Detener servicio', restart: 'Reiniciar servicio', reload: 'Recargar servicio', upgrade: 'Actualizar todo', 'security upgrade': 'Actualizaciones de seguridad' },
} : {
  password: 'Password', cancel: 'Cancel', close: 'Close', save: 'Save', project: 'Project', upload: 'Upload a file', backupnow: 'Back up the database now',
  server: 'Server', upsec: 'Install security updates', upall: 'Update everything', testalert: 'Send a test alert', rebootnow: 'Reboot the server',
  installtitle: 'Install', tool: 'Tool', pkgname: 'System package', install: 'Install', installnote: 'A project’s PHP, web server and database are installed from its deploy.yml with “versa provision”.',
  jobs: 'Tasks', activity: 'Activity', unlockT: 'Confirm your password', unlockP: 'To manage the server. It lasts 15 minutes without use.', unlock: 'Continue',
  start: 'Start', stop: 'Stop', restart: 'Restart', reload: 'Reload', logs: 'Logs', actions: 'Actions',
  running: 'running', okS: 'done', failedS: 'failed', task: 'Task', when: 'When', what: 'Action', ip: 'From', result: 'Result',
  confirmStop: 'Stop {0}?', stopP: 'Whatever depends on this service will stop working.', confirmRestart: 'Restart {0}?', restartP: 'It will be down for a few seconds.',
  confirmReboot: 'Reboot the server?', rebootP: 'Every site will be offline for a couple of minutes.', rebooting: 'Rebooting: this page will be back in a couple of minutes',
  confirmUp: 'Update the packages?', upP: 'Some services may restart during the update. The server doesn’t reboot.', confirmInstall: 'Install {0}?', installP: 'It is installed as root from the server’s repositories.',
  confirmDelete: 'Delete {0}?', deleteP: 'This can’t be undone.', del: 'Delete', download: 'Download', confirmOver: 'Replace {0}?', overP: 'A file with that name already exists.', replace: 'Replace',
  confirmLeave: 'Discard the changes?', leaveP: 'The file has unsaved changes.', discard: 'Discard',
  name2: 'Name', size2: 'Size', modified: 'Modified', perms: 'Permissions', up: 'Up one level', saved: 'Saved', dirty: 'Not saved (Ctrl+S saves)', editing: 'Changes apply at once.',
  editRelease: 'This file belongs to the live release: the next deploy replaces it. What must last goes in shared/ or in your repository.', doneT: 'Done', sent: 'Alert sent', backupStarted: 'Backup started',
  pendingSec: 'Pending updates: {0} security, {1} others', upToDate: 'Everything is up to date', noProjects: 'No projects registered',
  appdir: 'App', shareddir: 'Shared', historydir: 'Deploy history', backupsdir: 'Backups', rootdir: 'Root',
  tools: { redis: 'Redis', fail2ban: 'Fail2ban (bans attackers)', ufw: 'UFW firewall', updates: 'Automatic security updates', system: 'Swap and system settings', python: 'Python 3', node: 'Node.js' },
  errors: { wrong: 'Wrong password', too_many: 'Too many attempts: wait 15 minutes', busy: 'A task is already running', changed: 'The file changed on the server since you opened it: close it and open it again', exists: 'It already exists', missing: 'It doesn’t exist', denied: 'The project’s user has no permission', outside: 'That link leaves the project’s folder', too_large: 'It is too large', binary: 'Not a text file: download it', not_file: 'Only regular files', root_owned: 'The project’s user is missing: update the monitor with “versa provision <env> --only monitor”', root_user: 'This project is deployed as root: its files can’t be opened here', no_alerts: 'No alerts set up: add provision.alerts and notifications to deploy.yml', unavailable: 'The versa-monitor service does not answer', failed: 'Failed', bad_request: 'Invalid value' },
  verbs: { unlock: 'Password confirmed', reboot: 'Server reboot', backup: 'Backup', 'test-alert': 'Test alert', read: 'File opened', write: 'File edited', upload: 'File uploaded', delete: 'File deleted', download: 'File downloaded', start: 'Start service', stop: 'Stop service', restart: 'Restart service', reload: 'Reload service', upgrade: 'Update everything', 'security upgrade': 'Security updates' },
});
document.querySelectorAll('[data-t]').forEach(e => { e.textContent = T[e.dataset.t]; });

// ---- dialogs and requests

let answer = null;
$('ask').addEventListener('close', () => {
  const ok = $('ask').returnValue === 'ok';
  $('ask').returnValue = '';
  const value = $('askpassword').value;
  $('askpassword').value = '';
  answer?.(ok ? value || true : false);
});
function ask({ title, text = '', ok, password = false, error = '', danger = false }) {
  $('asktitle').textContent = title;
  $('asktext').textContent = text;
  $('askok').textContent = ok;
  $('askok').className = danger ? 'danger' : '';
  $('askpass').hidden = !password;
  $('askpassword').required = password;
  $('askerror').hidden = !error;
  $('askerror').textContent = error;
  $('askcancel').autofocus = !password;
  // Enter in the password field presses the first submit button: it must be this one
  $('askcancel').type = password ? 'button' : 'submit';
  $('ask').showModal();
  if (password) $('askpassword').focus();
  return new Promise(done => { answer = done; });
}
$('askcancel').addEventListener('click', () => { if ($('askcancel').type === 'button') $('ask').close(); });

let toastTimer;
function toast(text, bad) {
  $('toast').textContent = text;
  $('toast').className = 'toast' + (bad ? ' bad' : '');
  $('toast').hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { $('toast').hidden = true; }, bad ? 9000 : 4000);
}
const explain = e => (T.errors[e.code] || T.errors.failed) + (e.detail ? `: ${e.detail}` : '');

let unlocking = null; // several requests share one question
async function unlock() {
  for (let error = ''; ;) {
    const password = await ask({ title: T.unlockT, text: T.unlockP, ok: T.unlock, password: true, error });
    if (!password) throw Object.assign(new Error('cancelled'), { code: 'cancelled' });
    const r = await fetch('/api/manage/unlock', { method: 'POST', body: JSON.stringify({ password }) });
    if (r.ok) return;
    error = explain({ code: (await r.json().catch(() => ({}))).error });
  }
}
async function api(method, path, body) {
  for (;;) {
    const r = await fetch('/api/manage/' + path, { method, body: body === undefined || body instanceof Blob || typeof body === 'string' ? body : JSON.stringify(body) });
    if (r.status === 401) { location.href = '/login'; throw Object.assign(new Error('signed out'), { code: 'cancelled' }); }
    const out = await r.json().catch(() => ({ error: 'failed' }));
    if (r.ok) return out;
    if (out.error !== 'locked') throw Object.assign(new Error(out.error), { code: out.error, detail: out.detail });
    unlocking ||= unlock().finally(() => { unlocking = null; });
    await unlocking;
  }
}
// run an action from a button: disabled meanwhile, and the error shown
async function act(button, work) {
  if (button) button.disabled = true;
  try { await work(); } catch (e) { if (e.code !== 'cancelled') toast(explain(e), true); } finally { if (button) button.disabled = false; }
}
const onclick = (id, work) => $(id).addEventListener('click', () => act($(id), work));

// ---- views

async function show() {
  const view = ['projects', 'manage'].includes(location.hash.slice(1)) ? location.hash.slice(1) : 'overview';
  if (view !== 'projects' && dirty() && !await leave()) { history.replaceState(null, '', '#projects'); return; }
  for (const id of ['overview', 'projects', 'manage']) $(id).hidden = id !== view;
  document.querySelectorAll('nav a').forEach(a => { if (a.hash === '#' + view) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current'); });
  if (view === 'overview') drawCharts();
  if (view === 'projects') act(null, openProjects);
  if (view === 'manage') act(null, renderManage);
}
addEventListener('hashchange', show);

// ---- manage

const TOOLS = Object.keys(T.tools);
$('tool').append(...TOOLS.map(k => el('option', { value: k }, T.tools[k])));
$('installtool').addEventListener('submit', e => { e.preventDefault(); const step = $('tool').value; install({ step }, T.tools[step], e.submitter); });
$('installpkg').addEventListener('submit', e => { e.preventDefault(); const name = $('pkg').value.trim(); install({ package: name }, name, e.submitter); });
const install = (what, name, button) => act(button, async () => {
  if (await ask({ title: fill(T.confirmInstall, name), text: T.installP, ok: T.install })) followJob(await api('POST', 'install', what));
});
const upgrade = (id, security) => onclick(id, async () => {
  if (await ask({ title: T.confirmUp, text: T.upP, ok: $(id).textContent })) followJob(await api('POST', 'upgrade', { security }));
});
upgrade('upsec', true);
upgrade('upall', false);
onclick('testalert', async () => { await api('POST', 'test-alert'); toast(T.sent); });
onclick('reboot', async () => {
  if (await ask({ title: T.confirmReboot, text: T.rebootP, ok: T.rebootnow, danger: true })) { await api('POST', 'reboot'); toast(T.rebooting); }
});

function renderServices() {
  if (!state || $('manage').hidden) return;
  const s = state.snapshot;
  const pkgs = f => new Set(list(s.upgrades).filter(f).map(u => u.pkg)).size;
  const sec = pkgs(u => u.security), other = pkgs(u => !u.security);
  $('pending').textContent = sec + other ? fill(T.pendingSec, sec, other) : T.upToDate;
  const button = (u, action) => {
    const b = el('button', { type: 'button', class: 'plain', 'aria-label': `${T[action]}: ${u.name}` }, T[action]);
    b.addEventListener('click', () => act(b, async () => {
      const q = { stop: [T.confirmStop, T.stopP], restart: [T.confirmRestart, T.restartP] }[action];
      if (q && !await ask({ title: fill(q[0], u.name), text: q[1], ok: T[action], danger: action === 'stop' })) return;
      await api('POST', 'service', { unit: u.name, action });
      toast(`${u.name}: ${T.doneT.toLowerCase()}`);
      setTimeout(refresh, 3000);
      renderManage();
    }));
    return b;
  };
  const logs = u => {
    const b = el('button', { type: 'button', class: 'plain', 'aria-label': `${T.logs}: ${u.name}` }, T.logs);
    b.addEventListener('click', () => act(b, async () => {
      const out = await api('GET', 'logs?unit=' + encodeURIComponent(u.name));
      $('logstitle').textContent = `${T.logs}: ${u.name}`;
      $('logstext').textContent = out.log;
      $('logs').showModal();
      $('logstext').scrollTop = $('logstext').scrollHeight;
    }));
    return b;
  };
  table($('mservices'), T.services, [
    [T.name, u => u.name],
    [T.state, u => u.state === 'active' ? badge('good', T.active) : u.enabled ? badge('critical', T.down) : badge('', T.inactive)],
    [T.memory, u => u.mem_mb ? mb(u.mem_mb) : null, 'num'],
    [T.actions, u => el('div', { class: 'actions' }, ...(u.state === 'active' ? ['restart', 'reload', 'stop'] : ['start']).map(a => button(u, a)), logs(u))],
  ], list(s.units), true);
}
addEventListener('state', renderServices);

const jobBadge = s => badge({ ok: 'good', failed: 'critical', running: 'warning' }[s], { ok: T.okS, failed: T.failedS, running: T.running }[s]);
const jobName = t => { const m = /^install (.+)$/.exec(t); return m ? `${T.install}: ${T.tools[m[1]] || m[1]}` : T.verbs[t] || t; };
async function renderManage() {
  renderServices();
  const [jobs, audit] = await Promise.all([api('GET', 'jobs'), api('GET', 'audit')]);
  table($('jobs'), T.jobs, [
    [T.task, j => { const b = el('button', { type: 'button', class: 'link' }, jobName(j.title)); b.addEventListener('click', () => followJob(j)); return b; }],
    [T.when, j => ago(j.started)], [T.state, j => jobBadge(j.state)],
  ], jobs);
  table($('audit'), T.activity, [
    [T.when, a => new Date(a.time).toLocaleString(locale, { dateStyle: 'short', timeStyle: 'short' })],
    [T.what, a => [jobName(a.action), a.detail].filter(Boolean).join(' · ')], [T.ip, a => a.ip],
    [T.result, a => a.error ? badge('critical', T.failure) : badge('good', T.ok)],
  ], audit, true);
  const active = jobs.find(j => j.state === 'running');
  if (active && !following) followJob(active);
}
let following = null;
async function followJob(job) {
  following = job.id;
  $('jobcard').hidden = false;
  $('jobtitle').textContent = jobName(job.title);
  $('jobcard').scrollIntoView({ block: 'nearest' });
  try {
    while (following === job.id) {
      const j = await api('GET', 'job?id=' + encodeURIComponent(job.id));
      const log = $('joblog'), bottom = log.scrollTop + log.clientHeight >= log.scrollHeight - 30;
      log.textContent = j.log || '…';
      if (bottom) log.scrollTop = log.scrollHeight;
      $('jobstate').replaceChildren(jobBadge(j.state));
      if (j.state !== 'running') { following = null; if (job.state !== j.state) setTimeout(refresh, 5000); await renderManage(); return; }
      await new Promise(r => setTimeout(r, 2000));
    }
  } catch (e) { following = null; if (e.code !== 'cancelled') toast(explain(e), true); }
}

// ---- projects

let dir = 'current/app';
let open = null; // {path, sha, text}
const query = (path, more = {}) => '?' + new URLSearchParams({ project: $('project').value, path, ...more });
const join = (a, b) => (a ? a + '/' : '') + b;

async function openProjects() {
  if (!state) return;
  const apps = list(state.snapshot.apps);
  if ($('project').options.length !== apps.length) $('project').replaceChildren(...apps.map(a => el('option', {}, a.name)));
  if (!apps.length) { $('filelist').replaceChildren(el('p', { class: 'muted' }, T.noProjects)); return; }
  $('backup').hidden = !apps.find(a => a.name === $('project').value)?.has_backup;
  if (!open) await browse(dir);
}
addEventListener('state', () => { if (!$('projects').hidden && !$('project').options.length) act(null, openProjects); });
$('project').addEventListener('change', async () => { if (!open || await leave()) { closeEditor(); dir = 'current/app'; act(null, openProjects); } });
for (const [path, key] of [['', 'rootdir'], ['current/app', 'appdir'], ['shared', 'shareddir'], ['history', 'historydir'], ['backups', 'backupsdir']]) {
  const b = el('button', { type: 'button', class: 'plain' }, T[key]);
  b.addEventListener('click', () => act(b, () => browse(path)));
  $('shortcuts').append(b);
}

async function browse(path) {
  const files = await api('GET', 'files' + query(path));
  dir = path;
  const link = (text, to) => { const b = el('button', { type: 'button', class: 'link' }, text); b.addEventListener('click', () => act(b, () => browse(to))); return b; };
  const parts = path ? path.split('/') : [];
  $('crumbs').replaceChildren(link($('project').value, ''), ...parts.flatMap((p, i) => [' / ', link(p, parts.slice(0, i + 1).join('/'))]));
  files.sort((a, b) => b.dir - a.dir || a.name.localeCompare(b.name));
  const small = (text, label, work) => { const b = el('button', { type: 'button', class: 'plain', 'aria-label': label }, text); b.addEventListener('click', () => act(b, work)); return b; };
  table($('filelist'), T.files, [
    [T.name2, f => {
      const b = el('button', { type: 'button', class: 'link' }, (f.dir ? '📁 ' : '📄 ') + f.name);
      b.addEventListener('click', () => act(b, () => f.dir ? browse(join(path, f.name)) : edit(join(path, f.name))));
      return el('div', {}, b, f.link ? el('span', { class: 'muted' }, ' → ' + f.link) : null);
    }],
    [T.size2, f => f.dir ? null : bytes(f.size), 'num'],
    [T.modified, f => new Date(f.mtime).toLocaleString(locale, { dateStyle: 'short', timeStyle: 'short' })],
    [T.perms, f => f.mode],
    [T.actions, f => f.dir ? '' : el('div', { class: 'actions' },
      small(T.download, `${T.download}: ${f.name}`, async () => {
        await api('GET', 'jobs'); // asks for the password first, if needed
        location.href = '/api/manage/download' + query(join(path, f.name));
      }),
      f.link ? null : small(T.del, `${T.del}: ${f.name}`, async () => {
        if (!await ask({ title: fill(T.confirmDelete, f.name), text: T.deleteP, ok: T.del, danger: true })) return;
        await api('DELETE', 'file' + query(join(path, f.name)));
        await browse(path);
      }))],
  ], files, true);
}

onclick('backup', async () => { await api('POST', 'backup', { project: $('project').value }); toast(T.backupStarted); });
onclick('uploadbtn', async () => $('uploadfile').click());
$('uploadfile').addEventListener('change', () => act($('uploadbtn'), async () => {
  const file = $('uploadfile').files[0];
  $('uploadfile').value = '';
  if (!file) return;
  const to = join(dir, file.name);
  try { await api('POST', 'upload' + query(to), file); } catch (e) {
    if (e.code !== 'exists') throw e;
    if (!await ask({ title: fill(T.confirmOver, file.name), text: T.overP, ok: T.replace, danger: true })) return;
    await api('POST', 'upload' + query(to, { arg: 'overwrite' }), file);
  }
  toast(`${file.name}: ${T.doneT.toLowerCase()}`);
  await browse(dir);
}));

const dirty = () => open !== null && $('edittext').value !== open.text;
const leave = () => dirty() ? ask({ title: T.confirmLeave, text: T.leaveP, ok: T.discard, danger: true }) : true;
function closeEditor() {
  open = null;
  $('editor').hidden = true;
  $('browser').hidden = false;
}
async function edit(path) {
  const f = await api('GET', 'file' + query(path));
  $('edittext').value = f.content;
  // the browser turns CRLF into LF: kept to write the file back as it was
  open = { path, sha: f.sha, text: $('edittext').value, crlf: /\r\n/.test(f.content) && !/[^\r]\n/.test(f.content) };
  $('editname').textContent = path;
  $('edithint').textContent = /^releases\//.test(f.real) ? T.editRelease : T.editing;
  $('editstate').textContent = '';
  $('browser').hidden = true;
  $('editor').hidden = false;
  $('edittext').focus();
  $('edittext').setSelectionRange(0, 0);
  $('edittext').scrollTop = 0;
}
const saveFile = () => act($('editsave'), async () => {
  if (!open) return;
  const text = $('edittext').value;
  const f = await api('PUT', 'file' + query(open.path, { arg: open.sha }), open.crlf ? text.replaceAll('\n', '\r\n') : text);
  open.sha = f.sha;
  open.text = text;
  $('editstate').textContent = dirty() ? T.dirty : T.saved;
  toast(T.saved);
});
$('editsave').addEventListener('click', saveFile);
onclick('editclose', async () => { if (await leave()) { closeEditor(); await browse(dir); } });
$('edittext').addEventListener('input', () => { $('editstate').textContent = dirty() ? T.dirty : ''; });
$('edittext').addEventListener('keydown', e => {
  if ((e.ctrlKey || e.metaKey) && e.key === 's') { e.preventDefault(); saveFile(); }
});
addEventListener('beforeunload', e => { if (dirty()) e.preventDefault(); });

addEventListener('state', show, { once: true });
