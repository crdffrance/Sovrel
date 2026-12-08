import { Call, Events } from '/wails/runtime.js';

const $ = id => document.getElementById(id);
const call = (method, ...args) => Call.ByName(`main.Service.${method}`, ...args);
const state = { busy: false, overview: null, operation: null, cancellable: false, update: null };

function showNotice(message, error = false) {
  const notice = $('notice');
  notice.textContent = message;
  notice.classList.toggle('error', error);
  notice.hidden = !message;
}
function appendActivity(label, output) {
  const log = $('activity-log');
  log.textContent = `[${new Date().toLocaleTimeString()}] ${label}\n${output || 'Completed.'}\n\n` + (log.textContent === 'Ready.' ? '' : log.textContent);
}
function setBusy(value) {
  state.busy = value;
  document.querySelectorAll('button').forEach(button => { if (button.id !== 'refresh' && button.id !== 'operation-cancel') button.disabled = value; });
  $('refresh').disabled = value;
  $('operation-cancel').disabled = !value || !state.cancellable;
  if (!value) {
    $('update-download').disabled = !state.update?.available;
    $('update-install').disabled = !state.update?.available;
    $('update-rollback').disabled = !state.update?.previous;
  }
}
function beginOperation(label, method) {
  state.operation = label;
  state.cancellable = ['BackupNow', 'Restore', 'Verify', 'Prune', 'ReplicaSync'].includes(method);
  $('operation-panel').hidden = false;
  $('operation-title').textContent = label;
  $('operation-detail').textContent = 'Preparing…';
  $('operation-percent').textContent = '';
  $('operation-progress').removeAttribute('value');
  $('operation-cancel').disabled = !state.cancellable;
}
function operationLine(line) {
  if (!state.operation || !line) return;
  const progress = line.match(/(?:Backup|Restore|Verify|Verification|Prune)[^\n]*?\b(\d{1,3})%/i);
  if (progress) {
    const percent = Math.min(100, Number(progress[1]));
    $('operation-progress').value = percent;
    $('operation-percent').textContent = `${percent}%`;
  }
  $('operation-detail').textContent = line.slice(0, 240);
}
async function action(label, method, ...args) {
  if (state.busy) return;
  setBusy(true);
  beginOperation(label, method);
  showNotice(`${label} is running…`);
  try {
    const result = await call(method, ...args);
    appendActivity(label, result);
    showNotice(method === 'DownloadUpdate' ? result : `${label} completed.`);
    $('operation-progress').value = 100;
    $('operation-percent').textContent = '100%';
    try { await refresh(); }
    catch (error) { appendActivity('Refresh', String(error)); showNotice(`${label} completed, but status refresh failed: ${error?.message || error}`, true); }
  } catch (error) {
    appendActivity(label, String(error));
    const message = error?.message || String(error);
    showNotice(/context canceled|operation cancelled|operation canceled/i.test(message) ? `${label} cancelled.` : `${label}: ${message}`, true);
  } finally { state.operation = null; state.cancellable = false; setBusy(false); }
}
function rows(text) { return (text || '').split('\n').map(line => line.trim()).filter(Boolean); }
function renderSources(raw) {
  const list = $('sources-list'); list.replaceChildren();
  const sources = rows(raw).filter(line => !line.startsWith('INFO[') && line !== 'BACKUP NAME\tPATH');
  $('source-count').textContent = String(sources.length);
  if (!sources.length) { list.textContent = 'No directories configured yet.'; return; }
  for (const source of sources) {
    const cells = source.split('\t');
    const item = document.createElement('div'); item.className = 'row';
    const text = document.createElement('div');
    const title = document.createElement('strong'); title.textContent = cells.at(-1) || source;
    const details = document.createElement('small'); details.textContent = cells.slice(0, -1).join(' · ');
    text.append(title, details);
    const remove = document.createElement('button'); remove.className = 'subtle'; remove.textContent = 'Remove';
    remove.addEventListener('click', () => { if (confirm(`Stop backing up ${title.textContent}? Existing snapshots stay available.`)) action('Remove directory', 'RemoveDirectory', title.textContent); });
    item.append(text, remove); list.append(item);
  }
}
function renderDatabases(raw) {
  const list = $('databases-list'); list.replaceChildren();
  const entries = rows(raw).filter(line => line !== 'BACKUP NAME\tENGINE\tDATABASE').map(line => line.split('\t')).filter(cells => cells.length === 3);
  if (!entries.length) { list.textContent = 'No SQL databases configured.'; return; }
  for (const [job, engine, database] of entries) {
    const item = document.createElement('div'); item.className = 'row';
    const info = document.createElement('div'); const title = document.createElement('strong'); title.textContent = job;
    const detail = document.createElement('small'); detail.textContent = `${engine} · ${database}`; info.append(title, detail);
    const remove = document.createElement('button'); remove.className = 'subtle'; remove.textContent = 'Remove';
    remove.onclick = () => { if (confirm(`Stop backing up ${job}? Existing snapshots stay available.`)) action('Remove database', 'RemoveDatabase', job); };
    item.append(info, remove); list.append(item);
  }
}
function renderSnapshots(raw) {
  const entries = rows(raw).filter(line => !line.startsWith('INFO[')).map(line => line.split('\t')).filter(cells => cells.length >= 4);
  $('snapshot-count').textContent = String(entries.length);
  const target = $('snapshots-list'), latest = $('latest-list'); target.replaceChildren(); latest.replaceChildren();
  if (!entries.length) { target.textContent = 'No restore points yet.'; latest.textContent = 'No restore points yet.'; return; }
  for (const [index, cells] of entries.entries()) {
    const [id, time, host, job] = cells;
    const item = document.createElement('button'); item.className = 'row'; item.style.width = '100%'; item.style.color = 'inherit'; item.style.textAlign = 'left';
    const info = document.createElement('span');
    const title = document.createElement('strong'); title.textContent = `${job} · ${new Date(time).toLocaleString()}`;
    const sub = document.createElement('small'); sub.textContent = `${host} · ${id}`;
    info.append(title, sub); item.append(info);
    item.addEventListener('click', () => { $('restore-snapshot').value = id; document.querySelector('[data-view="restore"]').click(); });
    target.append(item);
    if (index < 4) { const preview = item.cloneNode(true); preview.addEventListener('click', () => item.click()); latest.append(preview); }
  }
}
async function refresh() {
  const data = await call('Overview');
  state.overview = data;
  $('version').textContent = `Version ${data.version}`;
  $('header-version').textContent = data.version;
  $('about-version').textContent = `Version ${data.version}`;
  if ($('setup-host').value === 'backup-host' && data.host) $('setup-host').value = data.host;
  $('setup-nav').hidden = !data.needsSetup;
  if (data.needsSetup) {
    $('setup-recover').checked = Boolean(data.needsRecovery);
    showRecovery();
    $('setup-nav').click();
    $('status-text').textContent = data.needsRecovery ? 'Existing vault found. Reconnect it with the original repository prefix and recovery kit.' : 'Repository not configured.';
    return;
  }
  $('status-text').textContent = data.status || data.error || 'Repository not configured.';
  $('agent-text').textContent = data.agent || 'Agent not configured.';
  const running = /running=true|running: true|active/i.test(data.agent || '');
  $('agent-state').textContent = running ? 'Running' : 'Stopped';
  $('agent-dot').classList.toggle('on', running);
  $('agent-label').textContent = running ? 'Agent running' : 'Agent stopped';
  renderSources(data.sources); renderDatabases(data.databases); renderSnapshots(data.snapshots);
  if (data.error && !data.status) showNotice(`Configuration needed: ${data.error}`, true);
}
$('setup-host').value = 'backup-host';
function showBackend() { document.querySelectorAll('.setup-backend').forEach(section => { section.hidden = section.dataset.backend !== $('setup-type').value; }); }
$('setup-type').onchange = showBackend;
function showRecovery() {
  const recovering = $('setup-recover').checked;
  $('setup-recovery-fields').hidden = !recovering;
  $('setup-encryption').disabled = recovering;
  $('setup-heading').textContent = recovering ? 'Reconnect your existing repository' : 'Set up your first backup';
  $('setup-start').textContent = recovering ? 'Verify and recover repository' : 'Initialize repository';
}
$('setup-recover').onchange = showRecovery;
$('recover-nav').addEventListener('click', () => { $('setup-recover').checked = true; showRecovery(); });
$('setup-nav').addEventListener('click', () => { $('setup-recover').checked = Boolean(state.overview?.needsRecovery); showRecovery(); });
$('setup-choose-source').onclick = async () => { try { const directory = await call('ChooseDirectory'); if (directory) $('setup-source').value = directory; } catch (error) { showNotice(String(error), true); } };
$('setup-start').onclick = async () => {
  if (state.busy) return;
  const phrase = $('setup-phrase').value;
  if (phrase.length < 24 || phrase !== $('setup-confirm').value) { showNotice('Enter the same secret phrase twice, with at least 24 characters.', true); return; }
  const request = {
    host: $('setup-host').value.trim(), source: $('setup-source').value.trim(), repositoryType: $('setup-type').value,
    bucket: $('setup-bucket').value.trim(), region: $('setup-region').value.trim(), endpoint: $('setup-endpoint').value.trim(),
    accessKeyId: $('setup-access').value.trim(), secretAccessKey: $('setup-access-secret').value,
    localPath: $('setup-local').value.trim(), smbShare: $('setup-share').value.trim(), smbUser: $('setup-user').value.trim(),
    smbPassword: $('setup-password').value, smbDomain: $('setup-domain').value.trim(), encryption: $('setup-encryption').value,
    phrase, backupInterval: 'daily', backupTime: '02:15', verifyInterval: '7d', pruneInterval: '7d',
    retentionDays: Number($('setup-retention').value), recover: $('setup-recover').checked,
    recoveryKit: $('setup-kit').value.trim(), prefix: $('setup-prefix').value.trim()
  };
  setBusy(true); showNotice(request.recover ? 'Verifying existing repository…' : 'Initializing repository…');
  try {
    const result = await call('Setup', request);
    appendActivity('Repository setup', result);
    showNotice(result);
    await refresh();
    document.querySelector('[data-view="overview"]').click();
  } catch (error) { showNotice(`Setup: ${error?.message || error}`, true); }
  finally {
    request.phrase = request.secretAccessKey = request.smbPassword = '';
    for (const id of ['setup-phrase','setup-confirm','setup-access-secret','setup-password']) $(id).value = '';
    setBusy(false);
  }
};
document.querySelectorAll('[data-view]').forEach(button => button.addEventListener('click', () => {
  document.querySelectorAll('[data-view], .view').forEach(node => node.classList.remove('active'));
  button.classList.add('active'); $(button.dataset.view).classList.add('active');
  $('page-title').textContent = button.textContent;
}));
$('refresh').onclick = () => refresh().catch(error => showNotice(String(error), true));
$('backup-now').onclick = () => action('Backup', 'BackupNow');
$('add-source').onclick = async () => { try { const directory = await call('ChooseDirectory'); if (directory) action('Add directory', 'AddDirectory', directory); } catch (error) { showNotice(String(error), true); } };
$('database-add').onclick = async () => {
  const request = { job:$('database-job').value.trim(), engine:$('database-engine').value, database:$('database-name').value.trim(), host:$('database-host').value.trim(), username:$('database-user').value.trim(), password:$('database-password').value };
  $('database-password').value = '';
  await action('Add database', 'AddDatabase', request);
  request.password = '';
};
$('choose-destination').onclick = async () => { try { const directory = await call('ChooseDirectory'); if (directory) $('restore-destination').value = directory; } catch (error) { showNotice(String(error), true); } };
$('restore-start').onclick = () => { if (!confirm('Restore the selected snapshot into this destination? Existing files will not be overwritten.')) return; action('Restore', 'Restore', $('restore-snapshot').value, $('restore-path').value, $('restore-destination').value); };
$('save-schedule').onclick = () => action('Save schedule', 'Schedule', $('schedule-backup').value, $('schedule-verify').value, $('schedule-prune').value, $('schedule-time').value);
$('enable-agent').onclick = () => action('Enable agent', 'AgentEnable');
$('disable-agent').onclick = () => action('Disable agent', 'AgentDisable');
$('verify-full').onclick = () => action('Full verification', 'Verify', true);
$('prune-preview').onclick = () => action('Retention preview', 'Prune', false);
$('prune-apply').onclick = () => { if (confirm('Permanently delete snapshots outside retention?')) action('Retention cleanup', 'Prune', true); };
$('replica-sync').onclick = () => action('Replica synchronization', 'ReplicaSync');
$('operation-cancel').onclick = async () => {
  $('operation-cancel').disabled = true;
  try { showNotice(await call('CancelOperation')); }
  catch (error) { showNotice(`Cancellation: ${error?.message || error}`, true); }
};
$('clear-activity').onclick = () => { $('activity-log').textContent = 'Ready.'; };
$('about-open').onclick = () => $('about-dialog').showModal();
$('about-close').onclick = () => $('about-dialog').close();
async function checkUpdate() {
  try {
    const info = await call('CheckUpdate');
    state.update = info;
    $('update-status').textContent = info.available
      ? `Sovrel ${info.tag} is available. Installation needs administrator approval and will close this window.`
      : info.error ? `Could not check releases: ${info.error}` : `Sovrel ${info.current} is up to date.`;
    if (info.status?.state === 'failed') $('update-status').textContent = `Previous update failed: ${info.status.message}`;
    else if (info.status?.state === 'complete') $('update-status').textContent += ` ${info.status.message}`;
    $('update-download').disabled = !info.available;
    $('update-install').disabled = !info.available;
    $('update-rollback').disabled = !info.previous;
    showNotice(info.available ? `Update ${info.tag} is available.` : info.error ? `Update check: ${info.error}` : 'Sovrel is up to date.', Boolean(info.error));
  } catch (error) { showNotice(`Update check: ${error?.message || error}`, true); }
}
$('header-update').onclick = checkUpdate;
$('update-check').onclick = checkUpdate;
$('update-download').onclick = () => action('Download verified update', 'DownloadUpdate');
$('update-install').onclick = async () => {
  if (!state.update?.available || !confirm(`Install Sovrel ${state.update.tag}? Sovrel will close and ask for administrator approval.`)) return;
  try { showNotice(await call('InstallUpdate', false)); }
  catch (error) { showNotice(`Install update: ${error?.message || error}`, true); }
};
$('update-rollback').onclick = async () => {
  if (!state.update?.previous || !confirm('Restore the previous CLI and desktop app? Sovrel will close and ask for administrator approval.')) return;
  try { showNotice(await call('InstallUpdate', true)); }
  catch (error) { showNotice(`Restore previous version: ${error?.message || error}`, true); }
};
$('startup-toggle').onchange = async () => {
  const desired = $('startup-toggle').checked;
  try { showNotice(await call('SetStartup', desired)); }
  catch (error) { $('startup-toggle').checked = !desired; showNotice(`Start at sign-in: ${error?.message || error}`, true); }
};
$('enable-notifications').onclick = async () => {
  try { showNotice(await call('EnableNotifications')); }
  catch (error) { showNotice(`Notifications: ${error?.message || error}`, true); }
};
$('discover-shares').onclick = async () => {
  try {
    const shares = await call('DiscoverShares');
    const list = $('discovered-shares'); list.replaceChildren();
    if (!shares?.length) { list.textContent = 'No connected SMB shares found. Enter a share address above.'; return; }
    for (const share of shares) {
      const button = document.createElement('button'); button.className = 'row discovered-share';
      button.textContent = share; button.onclick = () => { $('setup-share').value = share; showNotice(`Selected ${share}`); };
      list.append(button);
    }
  } catch (error) { showNotice(`Share discovery: ${error?.message || error}`, true); }
};
try {
  Events.On('operation:line', event => operationLine(typeof event.data === 'string' ? event.data : String(event.data ?? '')));
  Events.On('agent:error', event => { appendActivity('Scheduled agent', String(event.data ?? 'Error')); showNotice('Scheduled backup needs attention. Review Activity.', true); });
} catch (error) { appendActivity('Desktop events', String(error)); }
call('StartupStatus').then(enabled => { $('startup-toggle').checked = Boolean(enabled); }).catch(() => {});
refresh().catch(error => showNotice(String(error), true));
checkUpdate().catch(error => showNotice(String(error), true));
