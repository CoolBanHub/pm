const $ = (selector) => document.querySelector(selector);
const $$ = (selector) => [...document.querySelectorAll(selector)];

const ICON = {
  sun: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41"/></svg>',
  moon: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"/></svg>',
};

// semantic order for state sorting (healthier first)
const STATE_ORDER = { RUNNING: 0, BACKOFF: 1, STOPPING: 2, STARTING: 3, STOPPED: 4, EXITED: 5, FATAL: 6 };

const ACTION_LABELS = { start: '启动', stop: '停止', restart: '重启', 'reset-restarts': '清零重启数', pause: '暂停', resume: '恢复' };

// 可隐藏的列：key 对应 body.hide-col-<key>、th.col-<key>、td.cell-<key>
const COLUMNS = [
  { key: 'group', label: '分组', width: 12 },
  { key: 'pid', label: 'PID', width: 5 },
  { key: 'ports', label: 'TCP 端口', width: 7 },
  { key: 'cpu', label: 'CPU', width: 5 },
  { key: 'mem', label: '内存', width: 7 },
  { key: 'gpu', label: 'GPU 内存', width: 7 },
  { key: 'children', label: '子进程', width: 5 },
  { key: 'goroutines', label: '协程', width: 6 },
  { key: 'up', label: '运行时间', width: 5 },
  { key: 'restarts', label: '重启', width: 5 },
];
function loadHiddenCols() {
  const raw = localStorage.getItem('pm-columns');
  if (raw === null) return ['goroutines']; // 首次使用默认隐藏协程列
  try { return JSON.parse(raw); } catch { return []; }
}
function saveHiddenCols() { localStorage.setItem('pm-columns', JSON.stringify([...state.hiddenCols])); }

const state = {
  token: sessionStorage.getItem('pm-session') || '',
  authRequired: false, pollStarted: false,
  processes: [], events: [],
  filter: 'all', groupFilter: 'all', query: '',
  selected: null, selectedNames: new Set(), editingName: null,
  logController: null, logPaused: false, confirmAction: null,
  deleting: new Set(),
  logContent: '', logQuery: '', logMatchIndex: -1,
  moreMenuName: null,
  restartEvents: new Map(),
  // new
  sortKey: 'name', sortDir: 'asc',
  lastSig: '', lastCount: -1, firstLoad: true,
  host: null, diskUsed: 0, diskTotal: 0,
  // GPU 内存是否可统计；null 表示尚未读到主机信息
  gpuSupported: null,
  hiddenCols: new Set(loadHiddenCols()),
};

async function api(path, options = {}) {
  const headers = { ...(options.headers || {}) };
  if (state.token) headers.Authorization = `Bearer ${state.token}`;
  if (options.body && !headers['Content-Type']) headers['Content-Type'] = 'application/json';
  const response = await fetch(path, { ...options, headers });
  const contentType = response.headers.get('content-type') || '';
  const body = contentType.includes('application/json') ? await response.json() : null;
  if (!response.ok) {
    if (response.status === 401 && state.token && path !== '/api/v1/login') sessionExpired();
    const error = new Error(body?.error || `请求失败 (${response.status})`);
    error.status = response.status;
    throw error;
  }
  return body;
}

/* ============================================================
   Bootstrap + connection
   ============================================================ */
async function bootstrap() {
  initTheme();
  try {
    const session = await api('/api/v1/session');
    state.authRequired = !!session.auth_required;
    if (session.authenticated) showApp();
    else if (state.authRequired) showAuth();
    else showApp();
  } catch (error) {
    showApp(); setConnection(false, error.message);
  }
}

function showAuth() { $('#auth-view').classList.remove('hidden'); $('#app').classList.add('hidden'); }
function showApp() {
  $('#auth-view').classList.add('hidden'); $('#app').classList.remove('hidden');
  $('#logout').classList.toggle('hidden', !state.authRequired);
  applyColumnVisibility();
  renderSkeleton();
  refreshAll();
  if (!state.pollStarted) {
    state.pollStarted = true;
    setInterval(loadProcesses, 2000);
    setInterval(loadEvents, 5000);
  }
}

function clearSession() {
  state.token = '';
  sessionStorage.removeItem('pm-session');
}

function sessionExpired() {
  if ($('#auth-view') && !$('#auth-view').classList.contains('hidden')) return;
  clearSession();
  $('#auth-error').textContent = '会话已过期，请重新登录';
  showAuth();
}

$('#logout').addEventListener('click', async () => {
  try { await api('/api/v1/logout', { method: 'POST' }); } catch { /* 会话可能已失效 */ }
  clearSession();
  $('#auth-error').textContent = '';
  showAuth();
});

$('#auth-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('#auth-error').textContent = '';
  try {
    const result = await api('/api/v1/login', {
      method: 'POST',
      body: JSON.stringify({ username: $('#username-input').value.trim(), password: $('#password-input').value }),
    });
    state.token = result.token;
    sessionStorage.setItem('pm-session', state.token);
    showApp();
  } catch (error) { $('#auth-error').textContent = error.message; }
});

async function refreshAll() { await Promise.allSettled([loadProcesses(), loadEvents()]); }
async function loadProcesses() {
  try {
    const data = await api('/api/v1/processes');
    state.processes = data.processes || [];
    state.host = data.host || null;
    state.diskUsed = data.disk_used || 0;
    state.diskTotal = data.disk_total || 0;
    const gpuSupported = !!data.host?.gpu_supported;
    if (gpuSupported !== state.gpuSupported) { state.gpuSupported = gpuSupported; applyColumnVisibility(); }
    const currentNames = new Set(state.processes.map(process => process.name));
    state.selectedNames = new Set([...state.selectedNames].filter(name => currentNames.has(name)));
    renderGroupOptions();
    setConnection(true); renderProcesses(); renderSummary();
    $('#updated-at').textContent = `更新于 ${formatTime(data.timestamp)}`;
    if (state.selected) {
      state.selected = state.processes.find(p => p.name === state.selected.name) || state.selected;
      renderDrawer();
    }
    state.firstLoad = false;
  } catch (error) { setConnection(false, error.message); }
}
async function loadEvents() {
  try {
    const data = await api('/api/v1/events?limit=200'); state.events = data.events || []; renderEvents();
    if (state.selected) loadRestartEvents(state.selected.name);
  }
  catch (error) { toast(error.message, true); }
}

function setConnection(online, detail = '') {
  const label = $('#connection-label');
  label.className = `connection ${online ? 'online' : 'offline'}`;
  label.innerHTML = `<i></i>${online ? '守护进程在线' : '连接中断'}`;
  label.title = detail;
}

/* ============================================================
   Theme
   ============================================================ */
function initTheme() {
  const stored = localStorage.getItem('pm-theme');
  if (stored === 'light' || stored === 'dark') document.documentElement.setAttribute('data-theme', stored);
  updateThemeToggle();
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => { if (!localStorage.getItem('pm-theme')) updateThemeToggle(); });
}
function effectiveTheme() {
  const attr = document.documentElement.getAttribute('data-theme');
  if (attr) return attr;
  return matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}
function toggleTheme() {
  const next = effectiveTheme() === 'dark' ? 'light' : 'dark';
  document.documentElement.setAttribute('data-theme', next);
  localStorage.setItem('pm-theme', next);
  updateThemeToggle();
}
function updateThemeToggle() {
  $('#theme-toggle').innerHTML = effectiveTheme() === 'dark' ? ICON.sun : ICON.moon;
  $('#theme-toggle').title = effectiveTheme() === 'dark' ? '切换到浅色' : '切换到暗色';
}
$('#theme-toggle').addEventListener('click', toggleTheme);

/* layout uses the comfortable row height only */

/* ============================================================
   Summary
   ============================================================ */
function pct(used, total) {
  if (!total) return '0%';
  return `${(used / total * 100).toFixed(1)}%`;
}
function renderSummary() {
  const running = state.processes.filter(p => p.state === 'RUNNING').length;
  const failed = state.processes.filter(p => p.state === 'FATAL').length;
  const idle = state.processes.length - running - failed;
  const memory = state.processes.reduce((sum, p) => sum + (p.memory_bytes || 0), 0);
  $('#summary-total').textContent = state.processes.length;
  $('#summary-groups').textContent = new Set(state.processes.map(p => p.group || 'default')).size;
  $('#summary-running').textContent = running;
  $('#summary-idle').textContent = idle;
  $('#summary-failed').textContent = failed;
  const memTotal = state.host?.memory_total || 0;
  $('#summary-memory').textContent = memTotal > 0
    ? `${formatBytes(memory)} / ${formatBytes(memTotal)} (${pct(memory, memTotal)})`
    : formatBytes(memory);
  // 磁盘占用是 PM 数据目录所在磁盘的整盘用量
  const diskTotal = state.diskTotal || 0;
  $('#summary-disk').textContent = diskTotal > 0
    ? `${formatBytes(state.diskUsed)} / ${formatBytes(diskTotal)} (${pct(state.diskUsed, diskTotal)})`
    : formatBytes(state.diskUsed);
  // GPU 内存：主机不支持统计时整张卡片保持隐藏
  $('#stat-gpu').classList.toggle('hidden', !state.gpuSupported);
  const gpu = state.processes.reduce((sum, p) => sum + (p.gpu_bytes || 0), 0);
  const gpuTotal = state.host?.gpu_memory_total || 0;
  // 有运行中的进程没测到时，合计不完整，不显示
  const gpuUnmeasured = state.processes.some(p => p.pid && p.gpu_bytes == null);
  $('#summary-gpu').textContent = gpuUnmeasured ? '-'
    : gpuTotal > 0 ? `${formatBytes(gpu)} / ${formatBytes(gpuTotal)} (${pct(gpu, gpuTotal)})`
    : formatBytes(gpu);
  const cores = state.host?.cpu_count || 0;
  $('#summary-cores').textContent = cores > 0 ? cores : '-';
  const thCpu = $('#th-cpu');
  if (thCpu && cores > 0) thCpu.title = `占单核 CPU 比例（满载 100%，${cores} 核满载为 ${cores * 100}%，可超 100%）`;
}
$$('.stat-card[data-state]').forEach(card => card.addEventListener('click', () => setStateFilter(card.dataset.state)));

/* ============================================================
   Process list: filter / sort / render (with anti-flicker)
   ============================================================ */
function visibleProcesses() {
  const query = state.query.toLowerCase();
  return state.processes.filter(process => {
    const searchable = `${process.name} ${process.group || 'default'} ${process.command} ${(process.args || []).join(' ')} ${(process.tcp_ports || []).join(' ')}`.toLowerCase();
    const category = process.state === 'RUNNING' ? 'running' : process.state === 'FATAL' ? 'failed' : 'stopped';
    return (!query || searchable.includes(query)) && (state.filter === 'all' || state.filter === category) && (state.groupFilter === 'all' || process.group === state.groupFilter);
  });
}
function displayedProcesses() { return sortProcesses(visibleProcesses()); }

function processAgeSec(p) {
  if (!p.started_at) return -1;
  const t = new Date(p.started_at).getTime();
  return Number.isNaN(t) ? -1 : (Date.now() - t) / 1000;
}
function sortProcesses(list) {
  const key = state.sortKey, dir = state.sortDir === 'asc' ? 1 : -1;
  const out = [...list];
  out.sort((a, b) => {
    let va, vb;
    switch (key) {
      case 'state': va = STATE_ORDER[a.state] ?? 9; vb = STATE_ORDER[b.state] ?? 9; break;
      case 'cpu': va = a.cpu_percent || 0; vb = b.cpu_percent || 0; break;
      case 'memory': va = a.memory_bytes || 0; vb = b.memory_bytes || 0; break;
      case 'gpu': va = a.gpu_bytes ?? -1; vb = b.gpu_bytes ?? -1; break;
      case 'children': va = a.child_processes || 0; vb = b.child_processes || 0; break;
      case 'goroutines': va = a.goroutines ?? -1; vb = b.goroutines ?? -1; break;
      case 'pid': va = a.pid || 0; vb = b.pid || 0; break;
      case 'ports': va = a.tcp_ports?.[0] ?? -1; vb = b.tcp_ports?.[0] ?? -1; break;
      case 'restarts': va = a.restarts || 0; vb = b.restarts || 0; break;
      case 'uptime': va = processAgeSec(a); vb = processAgeSec(b); break;
      case 'group': va = (a.group || 'default').toLowerCase(); vb = (b.group || 'default').toLowerCase(); break;
      default: va = a.name.toLowerCase(); vb = b.name.toLowerCase();
    }
    if (va < vb) return -1 * dir;
    if (va > vb) return 1 * dir;
    return a.name.localeCompare(b.name);
  });
  return out;
}
function updateSortIndicators() {
  $$('th[data-sort]').forEach(th => {
    if (th.dataset.sort === state.sortKey) th.dataset.sortDir = state.sortDir;
    else delete th.dataset.sortDir;
  });
}
$$('th[data-sort]').forEach(th => th.addEventListener('click', () => {
  const key = th.dataset.sort;
  if (state.sortKey === key) state.sortDir = state.sortDir === 'asc' ? 'desc' : 'asc';
  else { state.sortKey = key; state.sortDir = (key === 'name' || key === 'group') ? 'asc' : 'desc'; }
  updateSortIndicators();
  state.lastSig = ''; // force rebuild so new order animates
  renderProcesses();
}));

function rowMarkup(process, animate) {
  return `<tr data-name="${escapeAttr(process.name)}" class="${animate ? 'is-entering' : ''}">
    <td class="check-column"><input type="checkbox" data-select="${escapeAttr(process.name)}" aria-label="选择 ${escapeAttr(process.name)}" ${state.selectedNames.has(process.name) ? 'checked' : ''}></td>
    <td class="cell-name"><button class="process-name" data-detail="${escapeAttr(process.name)}" title="${escapeAttr(process.description ? `${process.name} — ${process.description}` : process.name)}">${escapeHTML(process.name)}</button>${process.description ? `<span class="process-description">${escapeHTML(process.description)}</span>` : ''}</td>
    <td class="cell-group" data-label="分组"><button class="group-tag group-button" data-edit-group="${escapeAttr(process.name)}" title="${escapeAttr(process.group || 'default')}">${escapeHTML(process.group || 'default')}</button></td>
    <td class="cell-state" data-label="状态">${statusBadge(process.state, '', process.paused, true)}</td>
    <td class="num-col cell-pid" data-label="PID"><span class="metric">${process.pid || '-'}</span></td>
    <td class="cell-ports" data-label="TCP 端口" title="TCP 监听端口：${escapeAttr(formatTCPPorts(process.tcp_ports))}"><span class="metric">${escapeHTML(formatTCPPorts(process.tcp_ports))}</span></td>
    <td class="num-col cell-cpu" data-label="CPU"><span class="metric">${process.pid ? `${(process.cpu_percent || 0).toFixed(1)}%` : '-'}</span></td>
    <td class="num-col cell-mem" data-label="内存"><span class="metric">${process.pid ? formatBytes(process.memory_bytes || 0) : '-'}</span></td>
    <td class="num-col cell-gpu" data-label="GPU 内存"><span class="metric">${process.pid && process.gpu_bytes != null ? formatBytes(process.gpu_bytes) : '-'}</span></td>
    <td class="num-col cell-children" data-label="子进程"><span class="metric">${process.pid ? (process.child_processes || 0) : '-'}</span></td>
    <td class="num-col cell-goroutines" data-label="协程"><span class="metric">${process.pid && Number.isInteger(process.goroutines) ? process.goroutines : '-'}</span></td>
    <td class="num-col cell-up" data-label="运行时间">${escapeHTML(process.uptime || '-')}</td>
    <td class="num-col cell-restarts" data-label="重启">${process.restarts || 0}</td>
    <td class="cell-actions"><div class="row-actions">${rowActionButtons(process)}</div></td>
  </tr>`;
}
function renderSkeleton() {
  $('#process-count').textContent = '加载中…';
  $('#empty-state').classList.add('hidden');
  $('#process-list').innerHTML = Array.from({ length: 6 }).map(() =>
    `<tr class="skeleton-row"><td class="check-column"></td>${Array.from({ length: 12 }).map(() => '<td><span class="skeleton-cell">&nbsp;</span></td>').join('')}</tr>`
  ).join('');
}
function renderProcesses() {
  const processes = displayedProcesses();
  $('#process-count').textContent = `${processes.length} / ${state.processes.length} 个进程`;
  updateSelectionUI();
  if (processes.length === 0) {
    closeMoreMenu();
    $('#process-list').innerHTML = '';
    $('#empty-state').classList.remove('hidden');
    state.lastSig = ''; state.lastCount = -1;
    return;
  }
  $('#empty-state').classList.add('hidden');

  const sig = processes.map(p => `${p.name}:${p.group}:${p.state}:${p.paused}:${p.disabled}:${commandText(p)}`).join('|');
  if (sig === state.lastSig && processes.length === state.lastCount) {
    updateRowsInPlace(processes);   // smooth: only metrics drifted
    return;
  }
  const animate = state.firstLoad || state.lastCount !== processes.length;
  closeMoreMenu();
  $('#process-list').innerHTML = processes.map(p => rowMarkup(p, animate)).join('');
  state.lastSig = sig; state.lastCount = processes.length;
}
function updateRowsInPlace(processes) {
  const rows = $('#process-list').children;
  for (let i = 0; i < processes.length; i++) {
    const p = processes[i];
    const row = rows[i];
    if (!row || row.dataset.name !== p.name) continue;
    const setHTML = (sel, html) => { const el = row.querySelector(sel); if (el) el.innerHTML = html; };
    setHTML('.cell-pid', `<span class="metric">${p.pid || '-'}</span>`);
    const ports = formatTCPPorts(p.tcp_ports);
    setHTML('.cell-ports', `<span class="metric">${escapeHTML(ports)}</span>`);
    const portsCell = row.querySelector('.cell-ports'); if (portsCell) portsCell.title = `TCP 监听端口：${ports}`;
    setHTML('.cell-cpu', `<span class="metric">${p.pid ? `${(p.cpu_percent || 0).toFixed(1)}%` : '-'}</span>`);
    setHTML('.cell-mem', `<span class="metric">${p.pid ? formatBytes(p.memory_bytes || 0) : '-'}</span>`);
    setHTML('.cell-gpu', `<span class="metric">${p.pid && p.gpu_bytes != null ? formatBytes(p.gpu_bytes) : '-'}</span>`);
    setHTML('.cell-children', `<span class="metric">${p.pid ? (p.child_processes || 0) : '-'}</span>`);
    setHTML('.cell-goroutines', `<span class="metric">${p.pid && Number.isInteger(p.goroutines) ? p.goroutines : '-'}</span>`);
    const up = row.querySelector('.cell-up'); if (up) up.textContent = p.uptime || '-';
    const rs = row.querySelector('.cell-restarts'); if (rs) rs.textContent = String(p.restarts || 0);
  }
}

function renderGroupOptions() {
  const groups = [...new Set(state.processes.map(process => process.group || 'default'))].sort();
  const filter = $('#group-filter');
  filter.innerHTML = '<option value="all">全部分组</option>' + groups.map(group => `<option value="${escapeAttr(group)}">${escapeHTML(group)}</option>`).join('');
  if (groups.includes(state.groupFilter)) filter.value = state.groupFilter; else state.groupFilter = 'all';
  $('#group-options').innerHTML = groups.map(group => `<option value="${escapeAttr(group)}"></option>`).join('');
}

function updateSelectionUI() {
  const visible = visibleProcesses().map(process => process.name);
  const selectedVisible = visible.filter(name => state.selectedNames.has(name)).length;
  const selectAll = $('#select-all');
  selectAll.checked = visible.length > 0 && selectedVisible === visible.length;
  selectAll.indeterminate = selectedVisible > 0 && selectedVisible < visible.length;
  $('#selected-count').textContent = `已选择 ${state.selectedNames.size} 项`;
  $('#selection-bar').classList.toggle('hidden', state.selectedNames.size === 0);
  $('#bulk-apply').disabled = state.selectedNames.size === 0 || !$('#bulk-action').value;
}

function actionButtons(process) {
  const logs = `<button class="button quiet" data-logs="${escapeAttr(process.name)}">日志</button>`;
  if (process.paused) {
    return `${logs}<button class="button primary" data-action="resume" data-name="${escapeAttr(process.name)}">恢复</button>`;
  }
  if (isActiveState(process.state)) {
    return `${logs}<button class="button secondary" data-action="restart" data-name="${escapeAttr(process.name)}">重启</button><button class="button secondary" data-action="stop" data-name="${escapeAttr(process.name)}">停止</button><button class="button secondary" data-action="pause" data-name="${escapeAttr(process.name)}">暂停</button>`;
  }
  return `${logs}<button class="button secondary" data-action="pause" data-name="${escapeAttr(process.name)}">暂停</button><button class="button primary" data-action="start" data-name="${escapeAttr(process.name)}">启动</button>`;
}

function rowActionButtons(process) {
  let primary = '';
  if (process.paused) {
    primary = `<button class="button primary" data-action="resume" data-name="${escapeAttr(process.name)}">恢复</button>`;
  } else if (isActiveState(process.state)) {
    primary = `<button class="button secondary" data-action="restart" data-name="${escapeAttr(process.name)}">重启</button><button class="button secondary" data-action="stop" data-name="${escapeAttr(process.name)}">停止</button>`;
  } else {
    primary = `<button class="button primary" data-action="start" data-name="${escapeAttr(process.name)}">启动</button>`;
  }
  return `${primary}<button class="button secondary more-button" data-more="${escapeAttr(process.name)}" aria-expanded="false">更多<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg></button>`;
}

function moreMenuMarkup(process) {
  const pause = process.paused ? '' : `<button role="menuitem" data-action="pause" data-name="${escapeAttr(process.name)}"><span>暂停</span></button>`;
  const resetRestarts = process.restarts > 0 ? `<button role="menuitem" data-action="reset-restarts" data-name="${escapeAttr(process.name)}"><span>清零重启数</span></button>` : '';
  return `<button role="menuitem" data-logs="${escapeAttr(process.name)}"><span>查看日志</span></button>
    <button role="menuitem" data-edit="${escapeAttr(process.name)}"><span>编辑配置</span></button>
    ${resetRestarts}${pause}<button role="menuitem" class="danger" data-delete="${escapeAttr(process.name)}"><span>删除</span></button>`;
}

// 运行中（或正在启动/停止/退避重试）的进程删除前会先被停止
function isProcessActive(process) {
  return isActiveState(process.state);
}

function isActiveState(processState) {
  return ['RUNNING', 'BACKOFF', 'STARTING', 'STOPPING'].includes(processState);
}

function deleteConfirmText(name, process) {
  if (process && isProcessActive(process)) return `进程 ${name} 正在运行，删除会先停止它并从配置中移除，确认删除？`;
  return `确认删除进程 ${name}？将停止该进程并从配置中移除。`;
}

function closeMoreMenu() {
  $('#row-more-menu').classList.add('hidden');
  $$('[data-more][aria-expanded="true"]').forEach(button => button.setAttribute('aria-expanded', 'false'));
  state.moreMenuName = null;
}

function openMoreMenu(button) {
  const name = button.dataset.more;
  if (state.moreMenuName === name) return closeMoreMenu();
  const process = state.processes.find(item => item.name === name);
  if (!process) return;
  closeMoreMenu();
  const menu = $('#row-more-menu');
  menu.innerHTML = moreMenuMarkup(process);
  menu.classList.remove('hidden');
  button.setAttribute('aria-expanded', 'true');
  state.moreMenuName = name;
  const rect = button.getBoundingClientRect();
  const top = rect.bottom + 6 + menu.offsetHeight <= window.innerHeight
    ? rect.bottom + 6
    : Math.max(8, rect.top - menu.offsetHeight - 6);
  menu.style.top = `${top}px`;
  menu.style.left = `${Math.max(8, rect.right - menu.offsetWidth)}px`;
}

/* row interaction */
$('#process-list').addEventListener('click', (event) => {
  const checkbox = event.target.closest('[data-select]');
  if (checkbox) {
    if (checkbox.checked) state.selectedNames.add(checkbox.dataset.select); else state.selectedNames.delete(checkbox.dataset.select);
    updateSelectionUI(); return;
  }
  const detail = event.target.closest('[data-detail]');
  if (detail) return openDrawer(detail.dataset.detail);
  const group = event.target.closest('[data-edit-group]');
  if (group) return openProcessForm(group.dataset.editGroup, '#process-group');
  const logs = event.target.closest('[data-logs]');
  if (logs) { closeMoreMenu(); return openDrawer(logs.dataset.logs, 'logs'); }
  const more = event.target.closest('[data-more]');
  if (more) return openMoreMenu(more);
  const button = event.target.closest('[data-action]');
  if (button) { closeMoreMenu(); return requestAction(button.dataset.action, button.dataset.name); }
});

$('#row-more-menu').addEventListener('click', event => {
  const logs = event.target.closest('[data-logs]');
  if (logs) { closeMoreMenu(); return openDrawer(logs.dataset.logs, 'logs'); }
  const edit = event.target.closest('[data-edit]');
  if (edit) { closeMoreMenu(); return openProcessForm(edit.dataset.edit); }
  const remove = event.target.closest('[data-delete]');
  if (remove) {
    const process = state.processes.find(item => item.name === remove.dataset.delete);
    closeMoreMenu();
    return confirm(deleteConfirmText(remove.dataset.delete, process), () => deleteProcess(remove.dataset.delete));
  }
  const action = event.target.closest('[data-action]');
  if (action) { closeMoreMenu(); return requestAction(action.dataset.action, action.dataset.name); }
});
document.addEventListener('click', event => {
  if (!event.target.closest('[data-more]') && !event.target.closest('#row-more-menu')) closeMoreMenu();
  if (!event.target.closest('#column-toggle') && !event.target.closest('#column-menu')) closeColumnMenu();
});
window.addEventListener('resize', () => { closeMoreMenu(); closeColumnMenu(); });
window.addEventListener('scroll', () => { closeMoreMenu(); closeColumnMenu(); }, true);
$('#search').addEventListener('input', e => { state.query = e.target.value; renderProcesses(); });
$('#group-filter').addEventListener('change', e => { state.groupFilter = e.target.value; renderProcesses(); });
$('#state-filter').addEventListener('click', e => {
  const button = e.target.closest('button'); if (!button) return;
  setStateFilter(button.dataset.state);
});
function setStateFilter(filter) {
  $$('#state-filter button').forEach(item => item.classList.toggle('active', item.dataset.state === filter));
  state.filter = filter; renderProcesses();
}
$('#select-all').addEventListener('change', event => {
  visibleProcesses().forEach(process => event.target.checked ? state.selectedNames.add(process.name) : state.selectedNames.delete(process.name));
  renderProcesses();
});
$('#select-visible').addEventListener('click', () => {
  visibleProcesses().forEach(process => state.selectedNames.add(process.name)); renderProcesses();
});
$('#selection-clear').addEventListener('click', () => { state.selectedNames.clear(); renderProcesses(); });

/* ============================================================
   Column visibility (show / hide columns)
   ============================================================ */
function applyColumnVisibility() {
  // 主机不支持统计 GPU 内存时，这一列无论本地设置如何都隐藏
  const hidden = new Set(state.hiddenCols);
  if (state.gpuSupported === false) hidden.add('gpu');
  COLUMNS.forEach(({ key }) => document.body.classList.toggle(`hide-col-${key}`, hidden.has(key)));
  const reclaimedWidth = COLUMNS.reduce((sum, column) => sum + (hidden.has(column.key) ? column.width : 0), 0);
  document.documentElement.style.setProperty('--name-column-width', `calc(${15 + reclaimedWidth}% - 42px)`);
}
function renderColumnMenu() {
  // 不支持统计的主机不提供 GPU 内存这一项
  const columns = COLUMNS.filter(({ key }) => key !== 'gpu' || state.gpuSupported !== false);
  $('#column-menu').innerHTML = columns.map(({ key, label }) =>
    `<label><input type="checkbox" data-col="${escapeAttr(key)}" ${state.hiddenCols.has(key) ? '' : 'checked'}><span>${escapeHTML(label)}</span></label>`
  ).join('');
}
function toggleColumnMenu() {
  const menu = $('#column-menu');
  const button = $('#column-toggle');
  if (!menu.classList.contains('hidden')) return closeColumnMenu();
  renderColumnMenu();
  menu.classList.remove('hidden');
  button.setAttribute('aria-expanded', 'true');
  const rect = button.getBoundingClientRect();
  menu.style.top = `${rect.bottom + 6}px`;
  menu.style.left = `${Math.max(8, rect.right - menu.offsetWidth)}px`;
}
function closeColumnMenu() {
  $('#column-menu').classList.add('hidden');
  $('#column-toggle').setAttribute('aria-expanded', 'false');
}
$('#column-toggle').addEventListener('click', (event) => {
  event.stopPropagation();
  closeMoreMenu();
  toggleColumnMenu();
});
$('#column-menu').addEventListener('click', (event) => event.stopPropagation());
$('#column-menu').addEventListener('change', (event) => {
  const input = event.target.closest('[data-col]');
  if (!input) return;
  const key = input.dataset.col;
  if (input.checked) state.hiddenCols.delete(key); else state.hiddenCols.add(key);
  saveHiddenCols();
  applyColumnVisibility();
});

/* ============================================================
   Actions (start / stop / restart / bulk)
   ============================================================ */
// Action toasts. A request can wait for a process's stop timeout, so anything
// still running after a moment gets a pending toast until the result arrives.
function actionTarget(name) { return name === 'all' ? '全部进程' : name; }
function actionProgress(action, target) {
  return action === 'reset-restarts' ? `正在清零 ${target} 的重启数…` : `正在${ACTION_LABELS[action]} ${target}…`;
}
function actionDone(action, target) {
  return action === 'reset-restarts' ? `已清零 ${target} 的重启数` : `已${ACTION_LABELS[action]} ${target}`;
}
async function requestAction(action, name = 'all') {
  const destructive = action === 'stop' || action === 'restart' || action === 'reset-restarts' || action === 'pause';
  if (destructive) {
    const target = actionTarget(name);
    const message = action === 'reset-restarts' ? `确认将 ${target} 的重启数清零？` : `确认${ACTION_LABELS[action]} ${target}？`;
    return confirm(message, () => runAction(action, name));
  }
  return runAction(action, name);
}
async function runAction(action, name) {
  const done = pendingToast(actionProgress(action, actionTarget(name)));
  try {
    const path = name === 'all' ? `/api/v1/actions/${action}` : `/api/v1/processes/${encodeURIComponent(name)}/${action}`;
    await api(path, { method: 'POST' });
    if (action === 'restart') state.restartEvents.clear();
    done(); toast(actionDone(action, actionTarget(name))); spinRefresh(); await loadProcesses();
  } catch (error) { done(); toast(error.message, true); }
}
async function runBulkAction(action, names) {
  const target = `选中的 ${names.length} 个进程`;
  const done = pendingToast(actionProgress(action, target));
  try {
    await api(`/api/v1/actions/${action}`, { method: 'POST', body: JSON.stringify({ names }) });
    if (action === 'restart') state.restartEvents.clear();
    done(); toast(actionDone(action, target)); state.selectedNames.clear(); $('#bulk-action').value = ''; await loadProcesses();
  } catch (error) { done(); toast(error.message, true); }
}

$('#bulk-apply').addEventListener('click', () => {
  const action = $('#bulk-action').value;
  if (!action) return toast('请选择批量操作', true);
  const names = [...state.selectedNames];
  if (!names.length) return toast('请先选择进程', true);
  const execute = () => runBulkAction(action, names);
  if (action === 'stop' || action === 'restart' || action === 'reset-restarts' || action === 'pause') {
    const message = action === 'reset-restarts' ? `确认将选中的 ${names.length} 个进程重启数清零？` : `确认${ACTION_LABELS[action]}选中的 ${names.length} 个进程？`;
    confirm(message, execute);
  }
  else execute();
});
$('#bulk-action').addEventListener('change', updateSelectionUI);
$('#refresh').addEventListener('click', () => { spinRefresh(); refreshAll(); });
$('#events-refresh').addEventListener('click', loadEvents);
function spinRefresh() {
  $$('.refresh-ic').forEach(ic => { ic.classList.add('spinning'); setTimeout(() => ic.classList.remove('spinning'), 800); });
}

/* ============================================================
   Drawer
   ============================================================ */
function openDrawer(name, tab = 'overview') {
  state.selected = state.processes.find(p => p.name === name); if (!state.selected) return;
  $('#drawer-backdrop').classList.remove('hidden'); $('#process-drawer').classList.add('open');
  $('#process-drawer').setAttribute('aria-hidden', 'false'); renderDrawer(); switchTab(tab); loadRestartEvents(name);
}
function closeDrawer() {
  stopLogStream(); $('#drawer-backdrop').classList.add('hidden'); $('#process-drawer').classList.remove('open');
  $('#process-drawer').setAttribute('aria-hidden', 'true'); state.selected = null;
}
$('#drawer-close').addEventListener('click', closeDrawer);
$('#drawer-backdrop').addEventListener('click', closeDrawer);

function renderDrawer() {
  const p = state.selected; if (!p) return;
  $('#drawer-title').textContent = p.name; $('#drawer-state').outerHTML = statusBadge(p.state, 'drawer-state', p.paused);
  $('#tab-overview').innerHTML = `<div class="detail-grid">
    ${detail('状态', p.state)}${detail('所属分组', p.group || 'default')}${detail('PID', p.pid || '-')}${detail('CPU', p.pid ? `${(p.cpu_percent || 0).toFixed(1)}%` : '-')}${detail('内存', p.pid ? formatBytes(p.memory_bytes || 0) : '-')}${detail('GPU 内存', p.pid && p.gpu_bytes != null ? formatBytes(p.gpu_bytes) : '-')}
    ${detail('TCP 监听端口', p.pid ? formatTCPPorts(p.tcp_ports) : '-')}${detail('直接子进程', p.pid ? (p.child_processes || 0) : '-')}${detail('全部后代进程', p.pid ? (p.descendant_processes || 0) : '-')}${detail('Go 协程', p.pid && Number.isInteger(p.goroutines) ? p.goroutines : '-')}
    ${detail('运行时间', p.uptime || '-')}${detail('启动次数', p.starts)}${detail('重启次数', p.restarts)}${detail('重启策略', p.restart_policy)}
    ${detail('命令', commandText(p), true)}${detail('工作目录', p.directory || '-', true)}${detail('标准输出', p.stdout_log || '未配置', true)}${detail('标准错误', p.stderr_log || '未配置', true)}
    ${p.last_error ? detail('最近错误', p.last_error, true) : ''}</div>`;
  const resetRestarts = p.restarts > 0 ? `<button class="button quiet" data-action="reset-restarts" data-name="${escapeAttr(p.name)}">清零重启数</button>` : '';
  $('#drawer-actions').innerHTML = `<button class="button quiet" data-delete="${escapeAttr(p.name)}" title="删除进程">删除</button>${resetRestarts}<button class="button secondary" data-edit="${escapeAttr(p.name)}">编辑配置</button>${actionButtons(p)}`;
  renderDrawerEvents();
  renderDrawerRestarts();
}
$('#drawer-actions').addEventListener('click', e => {
  const edit = e.target.closest('[data-edit]'); if (edit) return openProcessForm(edit.dataset.edit);
  const remove = e.target.closest('[data-delete]'); if (remove) return confirm(deleteConfirmText(remove.dataset.delete, state.selected), () => deleteProcess(remove.dataset.delete));
  const logs = e.target.closest('[data-logs]'); if (logs) return switchTab('logs');
  const button = e.target.closest('[data-action]'); if (button) requestAction(button.dataset.action, button.dataset.name);
});

$$('.drawer-tabs button').forEach(button => button.addEventListener('click', () => switchTab(button.dataset.tab)));
function switchTab(tab) {
  $$('.drawer-tabs button').forEach(button => button.classList.toggle('active', button.dataset.tab === tab));
  $$('.tab-panel').forEach(panel => panel.classList.add('hidden')); $(`#tab-${tab}`).classList.remove('hidden');
  if (tab === 'logs') startLogStream(); else stopLogStream();
}

/* ============================================================
   Events
   ============================================================ */
function renderEvents() { replaceEventMarkup($('#event-list'), eventMarkup(state.events.slice(0, 50))); renderDrawerEvents(); }
function renderDrawerEvents() {
  if (!state.selected) return;
  replaceEventMarkup($('#drawer-events'), eventMarkup(state.events.filter(e => e.program === state.selected.name)));
}
function renderDrawerRestarts() {
  if (!state.selected) return;
  const events = state.restartEvents.get(state.selected.name)
    || state.events.filter(event => event.program === state.selected.name && event.type === 'restart');
  const markup = events.length
    ? events.map(restartEventMarkup).join('')
    : '<div class="empty-state compact">暂无重启记录</div>';
  replaceEventMarkup($('#drawer-restarts'), markup);
}
async function loadRestartEvents(name) {
  try {
    const query = new URLSearchParams({ program: name, type: 'restart', limit: '200' });
    const data = await api(`/api/v1/events?${query}`);
    state.restartEvents.set(name, data.events || []);
    if (state.selected?.name === name) renderDrawerRestarts();
  } catch (error) { toast(error.message, true); }
}
function eventMarkup(events) {
  if (!events.length) return '<div class="empty-state compact">暂无事件</div>';
  return events.map(event => event.type === 'restart' && event.restart
    ? restartEventMarkup(event)
    : `<div class="event-item"><span class="event-time">${formatDate(event.time)}</span><strong>${escapeHTML(event.program || 'daemon')}</strong><span class="event-type">${escapeHTML(eventTypeLabel(event.type))}</span><span class="event-message">${escapeHTML(event.message || event.state || '')}</span></div>`).join('');
}
function replaceEventMarkup(container, markup) {
  const openRecords = new Set([...container.querySelectorAll('.restart-record[open]')].map(item => item.dataset.eventId));
  const openLogs = new Set([...container.querySelectorAll('.restart-log[open]')].map(item => `${item.closest('.restart-record')?.dataset.eventId}:${item.dataset.stream}`));
  container.innerHTML = markup;
  container.querySelectorAll('.restart-record').forEach(item => { if (openRecords.has(item.dataset.eventId)) item.open = true; });
  container.querySelectorAll('.restart-log').forEach(item => {
    const key = `${item.closest('.restart-record')?.dataset.eventId}:${item.dataset.stream}`;
    if (openLogs.has(key)) item.open = true;
  });
}
function restartEventMarkup(event) {
  const restart = event.restart || {};
  const trigger = { automatic: '自动重启', manual: '手动重启', configuration: '配置变更' }[restart.trigger] || restart.trigger || '重启';
  const exitCode = Number.isInteger(restart.exit_code) ? restart.exit_code : '-';
  const error = restart.error ? `<div class="restart-error"><span>错误</span><code>${escapeHTML(restart.error)}</code></div>` : '';
  const logs = restartLogMarkup('标准错误', 'stderr', restart.stderr_log, restart.stderr_tail)
    + restartLogMarkup('标准输出', 'stdout', restart.stdout_log, restart.stdout_tail);
  return `<details class="restart-record" data-event-id="${Number(event.id) || 0}">
    <summary><span class="event-time">${formatDate(event.time)}</span><strong>${escapeHTML(event.program || 'daemon')}</strong><span class="restart-trigger">${escapeHTML(trigger)}</span><span class="event-message">${escapeHTML(restart.reason || event.message || '')}</span></summary>
    <div class="restart-snapshot">
      <div class="restart-meta"><div><span>旧 PID</span><code>${restart.previous_pid || '-'}</code></div><div><span>运行时长</span><code>${escapeHTML(restart.uptime || '-')}</code></div><div><span>退出码</span><code>${exitCode}</code></div><div><span>启动时间</span><code>${restart.started_at ? formatDate(restart.started_at) : '-'}</code></div></div>
      ${error}${logs || '<div class="restart-no-logs">未捕获到重启前日志</div>'}
    </div>
  </details>`;
}
function restartLogMarkup(label, stream, path, content) {
  if (!content) return '';
  return `<details class="restart-log" data-stream="${stream}"><summary><span>${label}</span><code>${escapeHTML(path || '')}</code></summary><pre>${escapeHTML(content)}</pre></details>`;
}
function eventTypeLabel(type) {
  return ({ started: '启动', exited: '退出', stopped: '停止', stopping: '停止中', backoff: '等待重启', fatal: '异常', configured: '配置变更', restarts_reset: '重启数清零' })[type] || type;
}

/* ============================================================
   Log streaming
   ============================================================ */
$('#log-stream').addEventListener('change', startLogStream);
$('#log-follow').addEventListener('change', e => { state.logPaused = !e.target.checked; });
$('#log-clear').addEventListener('click', () => { state.logContent = ''; state.logMatchIndex = -1; renderLog(); });
$('#log-search').addEventListener('input', event => {
  state.logQuery = event.target.value;
  state.logMatchIndex = state.logQuery ? 0 : -1;
  renderLog(true);
});
$('#log-search').addEventListener('keydown', event => {
  if (event.key !== 'Enter') return;
  event.preventDefault();
  moveLogMatch(event.shiftKey ? -1 : 1);
});
$('#log-match-prev').addEventListener('click', () => moveLogMatch(-1));
$('#log-match-next').addEventListener('click', () => moveLogMatch(1));
async function startLogStream() {
  stopLogStream(); if (!state.selected) return;
  state.logContent = '正在连接日志流...\n'; state.logMatchIndex = -1; renderLog();
  const controller = new AbortController(); state.logController = controller;
  try {
    const headers = state.token ? { Authorization: `Bearer ${state.token}` } : {};
    const response = await fetch(`/api/v1/logs/${encodeURIComponent(state.selected.name)}/stream?stream=${$('#log-stream').value}&tail=2000`, { headers, signal: controller.signal });
    if (!response.ok) { const body = await response.json(); throw new Error(body.error); }
    state.logContent = ''; renderLog();
    const reader = response.body.getReader(); const decoder = new TextDecoder(); let pending = '';
    while (true) {
      const { value, done } = await reader.read(); if (done) break;
      pending += decoder.decode(value, { stream: true });
      const frames = pending.split('\n\n'); pending = frames.pop();
      for (const frame of frames) {
        const line = frame.split('\n').find(item => item.startsWith('data: '));
        if (line) appendLog(JSON.parse(line.slice(6)));
      }
    }
  } catch (error) { if (error.name !== 'AbortError') appendLog(`\n[日志流错误] ${error.message}`); }
}
function stopLogStream() { if (state.logController) state.logController.abort(); state.logController = null; }
function appendLog(chunk) {
  state.logContent += chunk;
  if (state.logContent.length > 500000) state.logContent = state.logContent.slice(-400000);
  renderLog();
}
function logMatches() {
  const query = state.logQuery.toLocaleLowerCase();
  if (!query) return [];
  const content = state.logContent.toLocaleLowerCase();
  const matches = [];
  let offset = 0;
  while (matches.length < 1000) {
    const index = content.indexOf(query, offset);
    if (index < 0) break;
    matches.push(index); offset = index + Math.max(query.length, 1);
  }
  return matches;
}
function renderLog(focusMatch = false) {
  const output = $('#log-output');
  const matches = logMatches();
  if (!matches.length || !state.logQuery) {
    output.textContent = state.logContent;
    state.logMatchIndex = -1;
  } else {
    state.logMatchIndex = Math.max(0, Math.min(state.logMatchIndex, matches.length - 1));
    const fragment = document.createDocumentFragment();
    let offset = 0;
    matches.forEach((index, matchIndex) => {
      fragment.append(document.createTextNode(state.logContent.slice(offset, index)));
      const mark = document.createElement('mark');
      mark.className = matchIndex === state.logMatchIndex ? 'current' : '';
      mark.textContent = state.logContent.slice(index, index + state.logQuery.length);
      fragment.append(mark); offset = index + state.logQuery.length;
    });
    fragment.append(document.createTextNode(state.logContent.slice(offset)));
    output.replaceChildren(fragment);
  }
  const total = matches.length;
  $('#log-match-count').textContent = total ? `${state.logMatchIndex + 1} / ${total}${total === 1000 ? '+' : ''}` : '0 / 0';
  $('#log-match-prev').disabled = total === 0;
  $('#log-match-next').disabled = total === 0;
  if (focusMatch && total) output.querySelector('mark.current')?.scrollIntoView({ block: 'center' });
  else if (!state.logPaused && !state.logQuery) output.scrollTop = output.scrollHeight;
}
function moveLogMatch(direction) {
  const total = logMatches().length;
  if (!total) return;
  state.logMatchIndex = (state.logMatchIndex + direction + total) % total;
  renderLog(true);
}

/* ============================================================
   Process form (create / edit)
   ============================================================ */
$('#process-add').addEventListener('click', () => openProcessForm());
$('#process-form-close').addEventListener('click', closeProcessForm);
$('#process-form-cancel').addEventListener('click', closeProcessForm);
$('#process-name').addEventListener('blur', () => {
  const name = $('#process-name').value.trim();
  if (!name || state.editingName) return;
  if (!$('#process-stdout').value) $('#process-stdout').value = `logs/${name}.log`;
  if (!$('#process-stderr').value) $('#process-stderr').value = `logs/${name}.error.log`;
});

async function openProcessForm(name = '', focusField = '') {
  state.editingName = name || null;
  $('#process-form').reset();
  $('#process-group').value = 'default';
  $('#process-form-status').textContent = '';
  $('#process-form-title').textContent = name ? '编辑进程' : '添加进程';
  $('#process-modal').classList.remove('hidden');
  if (!name) { $('#process-name').focus(); return; }
  $('#process-form-status').textContent = '正在读取配置...';
  try {
    const data = await api(`/api/v1/processes/${encodeURIComponent(name)}/config`);
    fillProcessForm(data.program); $('#process-form-status').textContent = '';
    if (focusField) $(focusField)?.focus();
  } catch (error) { $('#process-form-status').textContent = error.message; }
}
function closeProcessForm() { $('#process-modal').classList.add('hidden'); state.editingName = null; }

function fillProcessForm(program) {
  $('#process-name').value = program.name || '';
  $('#process-description').value = program.description || '';
  $('#process-group').value = program.group || 'default';
  $('#process-priority').value = program.priority ?? 999;
  $('#process-command').value = program.command || '';
  $('#process-args').value = (program.args || []).join('\n');
  $('#process-directory').value = program.directory || '';
  $('#process-environment').value = Object.entries(program.environment || {}).sort(([a], [b]) => a.localeCompare(b)).map(([key, value]) => `${key}=${value}`).join('\n');
  $('#process-autostart').checked = Boolean(program.autostart);
  $('#process-restart').value = program.restart || 'unexpected';
  $('#process-restart-delay').value = program.restart_delay || '1s';
  $('#process-max-restarts').value = program.max_restarts ?? 5;
  $('#process-restart-window').value = program.restart_window || '1m';
  $('#process-exit-codes').value = (program.exit_codes || []).join(',');
  $('#process-start-secs').value = program.start_secs || '0s';
  $('#process-stop-signal').value = program.stop_signal || 'TERM';
  $('#process-stop-timeout').value = program.stop_timeout || '10s';
  $('#process-stdout').value = program.stdout_log || '';
  $('#process-stderr').value = program.stderr_log || '';
  $('#process-pprof-url').value = program.pprof_url || '';
  $('#process-log-size').value = Math.round((program.log_max_bytes || 0) / 1048576);
  $('#process-log-backups').value = program.log_backups ?? 3;
}

function processFormValue() {
  const environment = {};
  for (const rawLine of $('#process-environment').value.split('\n')) {
    const line = rawLine.trim(); if (!line) continue;
    const separator = line.indexOf('=');
    if (separator <= 0) throw new Error(`环境变量格式错误：${line}`);
    environment[line.slice(0, separator).trim()] = line.slice(separator + 1);
  }
  const exitCodes = [];
  for (const raw of $('#process-exit-codes').value.split(',')) {
    const code = raw.trim(); if (!code) continue;
    const parsed = Number(code);
    if (!Number.isInteger(parsed) || parsed < -1 || parsed > 255) throw new Error(`预期退出码必须是 -1 到 255 的整数：${code}`);
    exitCodes.push(parsed);
  }
  return {
    name: $('#process-name').value.trim(), description: $('#process-description').value.trim(), group: $('#process-group').value.trim(), command: $('#process-command').value.trim(),
    args: $('#process-args').value.split('\n').map(value => value.trim()).filter(Boolean),
    directory: $('#process-directory').value.trim(), environment, autostart: $('#process-autostart').checked,
    priority: Number($('#process-priority').value),
    restart: $('#process-restart').value, restart_delay: $('#process-restart-delay').value.trim(),
    max_restarts: Number($('#process-max-restarts').value), restart_window: $('#process-restart-window').value.trim(),
    exit_codes: exitCodes, start_secs: $('#process-start-secs').value.trim(),
    stop_signal: $('#process-stop-signal').value, stop_timeout: $('#process-stop-timeout').value.trim(),
    stdout_log: $('#process-stdout').value.trim(), stderr_log: $('#process-stderr').value.trim(),
    pprof_url: $('#process-pprof-url').value.trim(),
    log_max_bytes: Math.round(Number($('#process-log-size').value) * 1048576), log_backups: Number($('#process-log-backups').value),
  };
}

$('#process-form').addEventListener('submit', async event => {
  event.preventDefault(); $('#process-form-status').textContent = '正在保存...';
  try {
    const program = processFormValue();
    const editing = state.editingName;
    const path = editing ? `/api/v1/processes/${encodeURIComponent(editing)}` : '/api/v1/processes';
    await api(path, { method: editing ? 'PUT' : 'POST', body: JSON.stringify(program) });
    toast(`进程 ${program.name} 已${editing ? '保存' : '创建'}`); closeProcessForm(); closeDrawer(); await refreshAll();
  } catch (error) { $('#process-form-status').textContent = error.message; }
});

async function deleteProcess(name) {
  // The row can outlive the request for a poll or two; ignore repeat deletes until it settles.
  if (state.deleting.has(name)) return;
  state.deleting.add(name); closeDrawer();
  // A running process is stopped before it is removed, which waits for its stop timeout.
  const done = pendingToast(`正在停止并删除进程 ${name}…`);
  try {
    await api(`/api/v1/processes/${encodeURIComponent(name)}`, { method: 'DELETE' });
    done(); toast(`进程 ${name} 已删除`); state.selectedNames.delete(name); await refreshAll();
  } catch (error) { done(); toast(error.message, true); }
  finally { state.deleting.delete(name); }
}

/* ============================================================
   Config editor
   ============================================================ */
$('#config-open').addEventListener('click', openConfig);
$('#config-close').addEventListener('click', () => $('#config-modal').classList.add('hidden'));
async function openConfig() {
  $('#config-modal').classList.remove('hidden'); $('#config-status').textContent = '正在读取...';
  try { const data = await api('/api/v1/config'); $('#config-editor').value = data.content; $('#config-path').textContent = data.path; $('#config-status').textContent = ''; }
  catch (error) { $('#config-status').textContent = error.message; }
}
$('#config-validate').addEventListener('click', async () => {
  try { await api('/api/v1/config/validate', { method: 'POST', body: JSON.stringify({ content: $('#config-editor').value }) }); $('#config-status').textContent = '配置有效'; }
  catch (error) { $('#config-status').textContent = error.message; }
});
$('#config-save').addEventListener('click', () => confirm('保存配置并重新加载所有进程？', saveConfig));
async function saveConfig() {
  $('#config-status').textContent = '正在保存...';
  try {
    const data = await api('/api/v1/config', { method: 'PUT', body: JSON.stringify({ content: $('#config-editor').value, apply: true }) });
    $('#config-status').textContent = data.restart_required ? '已保存；Web 或运行目录变更需重启守护进程' : '配置已保存并已重新加载';
    toast($('#config-status').textContent); if (!data.restart_required) refreshAll();
  } catch (error) { $('#config-status').textContent = error.message; toast(error.message, true); }
}

/* ============================================================
   Confirm modal
   ============================================================ */
function confirm(message, action) {
  $('#confirm-message').textContent = message; state.confirmAction = action; $('#confirm-modal').classList.remove('hidden');
}
$('#confirm-cancel').addEventListener('click', closeConfirm);
$('#confirm-ok').addEventListener('click', () => { const action = state.confirmAction; closeConfirm(); action?.(); });
function closeConfirm() { $('#confirm-modal').classList.add('hidden'); state.confirmAction = null; }

/* ============================================================
   Toast (animated + dismissible)
   ============================================================ */
// duration 0 keeps the toast up until the returned remove() is called.
function toast(message, error = false, duration = 3500) {
  const item = document.createElement('div'); item.className = `toast ${error ? 'error' : ''}${duration ? '' : ' sticky'}`; item.textContent = message;
  let timer;
  const remove = () => { clearTimeout(timer); item.classList.add('leaving'); setTimeout(() => item.remove(), 240); };
  item.addEventListener('click', remove);
  $('#toasts').appendChild(item);
  if (duration) timer = setTimeout(remove, duration);
  return remove;
}
// Toast that appears only when an operation is still running after delay ms; the returned function dismisses it.
function pendingToast(message, delay = 400) {
  let dismiss;
  const timer = setTimeout(() => { dismiss = toast(message, false, 0); }, delay);
  return () => { clearTimeout(timer); dismiss?.(); };
}

/* ============================================================
   Global keys: Esc closes overlays
   ============================================================ */
function closeTopmost() {
  if (!$('#row-more-menu').classList.contains('hidden')) return closeMoreMenu();
  if (!$('#column-menu').classList.contains('hidden')) return closeColumnMenu();
  if (!$('#confirm-modal').classList.contains('hidden')) return closeConfirm();
  if (!$('#process-modal').classList.contains('hidden')) return closeProcessForm();
  if (!$('#config-modal').classList.contains('hidden')) return $('#config-modal').classList.add('hidden');
  if ($('#process-drawer').classList.contains('open')) return closeDrawer();
}
document.addEventListener('keydown', event => {
  if (event.key === 'Escape') { closeTopmost(); return; }
});

/* ============================================================
   Helpers
   ============================================================ */
function statusBadge(status, id = '', paused = false, compact = false) {
  const labels = { RUNNING: '运行中', STOPPED: '已停止', EXITED: '已退出', BACKOFF: '等待重启', STOPPING: '停止中', STARTING: '启动中', FATAL: '异常' };
  const cls = status === 'RUNNING' ? 'status-running' : status === 'FATAL' ? 'status-fatal' : status === 'BACKOFF' ? 'status-backoff' : '';
  const text = paused ? '已暂停' : (labels[status] || status);
  const klass = `status-badge${compact ? ' compact' : ''} ${paused ? 'status-backoff' : cls}`.trim();
  const attrs = compact ? ` title="${escapeAttr(text)}" aria-label="${escapeAttr(text)}"` : '';
  return `<span ${id ? `id="${id}"` : ''} class="${klass}"${attrs}>${compact ? '' : text}</span>`;
}
function detail(label, value, wide = false) { return `<div class="detail-item ${wide ? 'wide' : ''}"><span>${label}</span><code>${escapeHTML(String(value ?? '-'))}</code></div>`; }
function commandText(p) { return [p.command, ...(p.args || [])].join(' '); }
function formatTCPPorts(ports) { return ports?.length ? ports.join(', ') : '-'; }
function formatBytes(bytes) {
  if (!bytes) return '0 B'; const units = ['B', 'KB', 'MB', 'GB', 'TB']; let value = bytes, unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
  return `${value.toFixed(unit > 1 ? 1 : 0)} ${units[unit]}`;
}
function formatTime(value) { return new Date(value).toLocaleTimeString('zh-CN', { hour12: false }); }
function formatDate(value) { return new Date(value).toLocaleString('zh-CN', { hour12: false }); }
function escapeHTML(value) { const node = document.createElement('span'); node.textContent = value ?? ''; return node.innerHTML; }
function escapeAttr(value) { return escapeHTML(value).replaceAll('"', '&quot;'); }

bootstrap();
