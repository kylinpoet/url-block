/*
 * url-block 管理页脚本 —— students.js —— 学生机名册 / 机房布局 / 电源管理
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 学生机管理 ====================
const MODE_LABEL = {default: '跟随全局', block_all: '单独封禁', allow_all: '单独放行'};
const MODE_ORDER = {default: 0, block_all: 1, allow_all: 2};
const DefaultLayoutCols = 12;
let lastList = [], lastSig = '';
let selected = new Set();
let sortKey = 'seq', sortDir = 1;
let groups = [], groupFilter = '', groupRank = new Map();
let viewMode = 'grid'; // 学生机管理默认进入「机房布局」并自动开始画面监测（可切到列表视图）
let page = 1, pageSize = 20;
let filters = {keyword: '', online: '', mode: '', seat: ''};
let defaultLayout = {cols: 12, rows: 0}, roomLayouts = {};
let dragId = '';

function refreshGroupRank() {
  groupRank = new Map();
  groups.forEach((g, i) => groupRank.set(g, i));
  groupRank.set('', groups.length);
}
function rankOf(g) { return groupRank.has(g) ? groupRank.get(g) : groups.length; }

const SORTERS = {
  name: (a, b) => (a.name || '').localeCompare(b.name || '', 'zh-Hans-CN'),
  id: (a, b) => a.id.localeCompare(b.id),
  ip: (a, b) => (a.ip || '').localeCompare(b.ip || '', undefined, {numeric: true}),
  online: (a, b) => (b.online ? 1 : 0) - (a.online ? 1 : 0),
  mode: (a, b) => (MODE_ORDER[a.mode] ?? 9) - (MODE_ORDER[b.mode] ?? 9),
  ver: (a, b) => (a.client_version || '').localeCompare(b.client_version || ''),
  group: (a, b) => (rankOf(a.group) - rankOf(b.group)) || (a.group || '').localeCompare(b.group || ''),
  seen: (a, b) => new Date(a.last_seen || 0) - new Date(b.last_seen || 0),
  seq: (a, b) => (a.seq || 0) - (b.seq || 0),
  seat: (a, b) => ((a.row || 999) - (b.row || 999)) || ((a.col || 999) - (b.col || 999)),
};

async function loadStudents() {
  if (!authed) return;
  try {
    const d = await api('/api/students');
    const list = d.students || [];
    lastList = list;
    serverInfo.server_version = d.server_version || serverInfo.server_version;
    serverInfo.client_version = d.client_version || '';
    serverInfo.client_available = !!d.client_available;
    if (d.process_blacklist) setBlacklistLocal(d.process_blacklist, d.blacklist_disabled || []);
    setGroups(d.groups || []);
    applyLayoutConfig(d.layout);
    $('stuCount').textContent = list.length + ' 台';
    $('navStuCount').textContent = list.length;
    const online = list.filter(s => s.online).length;
    $('sideOnline').textContent = online;
    $('sideTotal').textContent = list.length;
    $('ovOnline').textContent = online;
    $('ovTotal').textContent = list.length;
    $('ovOnlineFoot').textContent = list.length ? `离线 ${list.length - online} 台` : '等待客户端上线';
    $('pillSrvVer').textContent = '服务端 ' + (serverInfo.server_version || '-');
    $('ovSrvVer').textContent = serverInfo.server_version || '-';
    $('setSrvVer').textContent = serverInfo.server_version || '-';
    $('aboutSrvVer').textContent = serverInfo.server_version || '-';
    updateOutdated(list);
    const ids = new Set(list.map(s => s.id));
    for (const id of [...selected]) if (!ids.has(id)) selected.delete(id);
    const sig = JSON.stringify(list.map(s => [s.id, s.name, s.ip, s.mode, s.group, s.online, s.row, s.col, s.mac, s.client_version]));
    if (sig !== lastSig || sig === '') {
      lastSig = sig;
      renderStudents(list);
      renderLayout(list);
    }
    syncSelection();
    renderPowerTable();
    updateTimes(list);
    if (scrOn) updateScreenFrames();
    if (activeView === 'students' && viewMode === 'grid') ensureScreenMonitor();
  } catch (e) {}
}

function updateOutdated(list) {
  const latest = serverInfo.client_version || '';
  const avail = serverInfo.client_available;
  const old = list.filter(s => s.client_version && latest && versionNewer(latest, s.client_version));
  const unknown = list.filter(s => !s.client_version);
  let html = '';
  if (!avail) {
    html = '<span style="color:var(--warn);">服务端目录未找到 urlblock-client.exe，无法自动升级</span>';
  } else if (!old.length) {
    html = '所有已上报版本的客户端均为最新（' + esc(latest) + '）';
    if (unknown.length) html += '，另有 ' + unknown.length + ' 台尚未上报版本（旧版客户端需手动升级一次）';
  } else {
    const show = old.slice(0, 6).map(s => esc(s.name || shortID(s.id)) + '（' + esc(s.client_version) + '）').join('、');
    html = '共 <b>' + old.length + '</b> 台待升级：' + show + (old.length > 6 ? ' <span class="badge warn">+' + (old.length - 6) + '</span>' : '');
  }
  $('ovOutdated').innerHTML = html;
  $('setOutdated').innerHTML = html;
  $('ovSrvVer').textContent = serverInfo.server_version || '-';
}

async function loadClientPkg() {
  try {
    const d = await api('/api/client/latest');
    serverInfo.client_pkg = d;
    let info;
    if (d.available) {
      info = `<span class="badge ok">可分发</span> 安装包版本 <code class="inline">${esc(d.version)}</code> · ${fmtSize(d.size)} · SHA-256 <code class="inline">${esc((d.sha256 || '').slice(0, 16))}…</code>`;
      if (d.mismatch) {
        info += `<br><span class="badge warn">版本不一致</span> 安装包 <code class="inline">${esc(d.package_version)}</code> / 服务端 <code class="inline">${esc(d.server_version)}</code>：请把本次编译的 <code>urlblock-client.exe</code> 复制到服务端同目录替换旧安装包，否则客户端无法升级到服务端版本`;
      } else if (!d.stamped) {
        info += `<br><span class="badge warn">旧版安装包</span> 未识别到客户端版本标记，无法确认安装包真实版本；请用本次编译的 <code>urlblock-client.exe</code> 替换`;
      }
    } else {
      info = '<span class="badge warn">未找到安装包</span> 请把 urlblock-client.exe 放到服务端同目录';
    }
    $('ovPkgInfo').innerHTML = info;
    $('setPkgInfo').innerHTML = info;
  } catch {}
}
async function refreshClients(btn) {
  btn.disabled = true;
  const orig = btn.textContent;
  btn.textContent = '唤醒中…';
  try {
    const d = await api('/api/client/refresh', {method: 'POST'});
    if (!d.available) {
      toast('已唤醒客户端，但服务端缺少客户端安装包（请把 urlblock-client.exe 放到服务端同目录）', false);
    } else if (d.warning) {
      toast('已唤醒 ' + (d.online || 0) + ' 台在线客户端；' + d.warning, false);
    } else if (d.outdated > 0) {
      toast('已唤醒 ' + (d.online || 0) + ' 台在线客户端，其中 ' + d.outdated + ' 台待升级到 ' + d.version + '，约 10 秒内自动完成', true);
    } else {
      toast('已唤醒 ' + (d.online || 0) + ' 台在线客户端，均已是最新版本（' + d.version + '）', true);
    }
    setTimeout(() => { loadStudents(); loadClientPkg(); }, 2500);
    setTimeout(() => { loadStudents(); loadClientPkg(); }, 7000);
  } catch (e) {
    toast('操作失败：' + e.message, false);
  } finally { btn.disabled = false; btn.textContent = orig; }
}
$('ovRefreshClients').addEventListener('click', e => refreshClients(e.currentTarget));
$('setRefreshClients').addEventListener('click', e => refreshClients(e.currentTarget));

// 布局参数
function applyLayoutConfig(cfg) {
  if (!cfg) return;
  defaultLayout = {cols: cfg.cols || DefaultLayoutCols, rows: cfg.rows || 0};
  roomLayouts = cfg.rooms || {};
  syncRoomInputs();
  updateLayoutTip();
}
function currentRoom() { const el = $('layoutRoom'); return el ? el.value : ''; }
function roomConfigOf(room) { return (room && roomLayouts[room]) ? roomLayouts[room] : defaultLayout; }
function syncRoomInputs() {
  const cfg = roomConfigOf(currentRoom());
  if (document.activeElement !== $('layoutCols')) $('layoutCols').value = cfg.cols;
  if (document.activeElement !== $('layoutRows')) $('layoutRows').value = cfg.rows;
}
function layoutCols() { let v = parseInt($('layoutCols').value, 10); if (isNaN(v) || v < 1) v = 12; if (v > 64) v = 64; return v; }
function layoutRows() { let v = parseInt($('layoutRows').value, 10); if (isNaN(v) || v < 0) v = 0; if (v > 64) v = 64; return v; }
function updateLayoutTip() {
  const cols = layoutCols(), rows = layoutRows(), room = currentRoom();
  const who = room ? `机房「${room}」` : '默认布局';
  $('layoutTip').textContent = rows > 0
    ? `${who}：每行 ${cols} 台 × ${rows} 排（容量 ${cols * rows} 台）`
    : `${who}：每行 ${cols} 台，行数按人数自动`;
}
function setGroups(list) {
  const same = JSON.stringify(list) === JSON.stringify(groups);
  groups = list;
  refreshGroupRank();
  if (same) return;
  const fill = (el, withNone) => {
    const cur = el.value;
    el.innerHTML = '';
    const o0 = document.createElement('option');
    o0.value = ''; o0.textContent = withNone ? '（移出分组）' : '全部分组';
    el.appendChild(o0);
    for (const g of groups) {
      const o = document.createElement('option');
      o.value = g; o.textContent = g;
      el.appendChild(o);
    }
    el.value = groups.includes(cur) ? cur : '';
  };
  fill($('groupFilter'), false);
  fill($('groupAssign'), true);
  groupFilter = $('groupFilter').value;
  fillLayoutRooms();
}
function fillLayoutRooms() {
  const el = $('layoutRoom');
  const cur = el.value;
  el.innerHTML = '';
  const o0 = document.createElement('option');
  o0.value = ''; o0.textContent = '默认（未单独设置的机房）';
  el.appendChild(o0);
  for (const g of groups) {
    const o = document.createElement('option');
    o.value = g; o.textContent = g;
    el.appendChild(o);
  }
  el.value = groups.includes(cur) ? cur : '';
  syncRoomInputs();
}
function visibleStudents(list) {
  const kw = (filters.keyword || '').trim().toLowerCase();
  return (list || []).filter(s => {
    if (groupFilter && (s.group || '') !== groupFilter) return false;
    if (filters.online === '1' && !s.online) return false;
    if (filters.online === '0' && s.online) return false;
    if (filters.mode && s.mode !== filters.mode) return false;
    const seated = s.row > 0 && s.col > 0;
    if (filters.seat === '1' && !seated) return false;
    if (filters.seat === '0' && seated) return false;
    if (kw) {
      const hay = ((s.name || '') + ' ' + (s.ip || '') + ' ' + (s.id || '')).toLowerCase();
      if (hay.indexOf(kw) < 0) return false;
    }
    return true;
  });
}
function filterActive() { return !!(filters.keyword || filters.online || filters.mode || filters.seat || groupFilter); }
function updateFilterTip(total) {
  const all = (lastList || []).length;
  $('filterTip').textContent = filterActive() ? `筛选出 ${total} 台 / 共 ${all} 台` : `共 ${all} 台`;
}
function sortStudents(list) {
  const cmp = SORTERS[sortKey] || SORTERS.seq;
  return list.slice().sort((a, b) =>
    (rankOf(a.group) - rankOf(b.group)) ||
    (cmp(a, b) * sortDir) ||
    ((a.seq || 0) - (b.seq || 0)) ||
    a.id.localeCompare(b.id));
}
function updateTimes(list) {
  $('stuBody').querySelectorAll('td.ts-cell').forEach(td => {
    const s = list.find(x => x.id === td.dataset.id);
    if (s) td.textContent = timeAgo(s.last_seen);
  });
}
// 通用表头排序：为表格内所有 th.sortable 绑定点击；状态存在 state（{key, dir}），点击后调用 onSort 重绘
function bindHeaderSort(table, state, onSort, defaultDir) {
  const ths = [...table.querySelectorAll('th.sortable')];
  defaultDir = defaultDir || {};
  function paint() {
    ths.forEach(th => {
      const on = th.dataset.sort === state.key;
      th.classList.toggle('active', on);
      const ico = th.querySelector('.sort-ico');
      if (ico) ico.textContent = on ? (state.dir === 1 ? ' ▲' : ' ▼') : '';
    });
  }
  ths.forEach(th => th.addEventListener('click', () => {
    const k = th.dataset.sort;
    if (state.key === k) state.dir = -state.dir;
    else { state.key = k; state.dir = defaultDir[k] !== undefined ? defaultDir[k] : 1; }
    paint();
    onSort();
  }));
  paint();
}
// IP 按数值段比较（192.168.1.9 排在 192.168.1.10 之前），非 IP 文本退化为字符串比较
function ipCompare(a, b) {
  const pa = String(a || '').split('.'), pb = String(b || '').split('.');
  const numA = pa.length === 4 && pa.every(x => /^\d{1,3}$/.test(x));
  const numB = pb.length === 4 && pb.every(x => /^\d{1,3}$/.test(x));
  if (numA && numB) {
    for (let i = 0; i < 4; i++) {
      const d = (+pa[i]) - (+pb[i]);
      if (d) return d;
    }
    return 0;
  }
  return String(a || '').localeCompare(String(b || ''));
}
function updateSortIcons() {
  document.querySelectorAll('#stuTable th.sortable').forEach(th => {
    const on = th.dataset.sort === sortKey;
    th.classList.toggle('active', on);
    th.querySelector('.sort-ico').textContent = on ? (sortDir === 1 ? ' ▲' : ' ▼') : '';
  });
}
document.querySelectorAll('#stuTable th.sortable').forEach(th => {
  th.addEventListener('click', () => {
    const k = th.dataset.sort;
    if (sortKey === k) sortDir = -sortDir;
    else { sortKey = k; sortDir = (k === 'seen' || k === 'online') ? -1 : 1; }
    updateSortIcons();
    renderStudents(lastList);
    syncSelection();
  });
});
function verCell(s) {
  const latest = serverInfo.client_version || '';
  const v = s.client_version || '';
  if (!v) return '<span class="hint">未上报</span>';
  if (latest && versionNewer(latest, v)) return `<span class="badge warn" title="可升级至最新版本 ${esc(latest)}">${esc(v)} ↑</span>`;
  return `<span class="badge ok">${esc(v)}</span>`;
}
function renderStudents(list) {
  const body = $('stuBody');
  const all = sortStudents(visibleStudents(list));
  const total = all.length;
  const pages = pageSize > 0 ? Math.max(1, Math.ceil(total / pageSize)) : 1;
  if (page > pages) page = pages;
  if (page < 1) page = 1;
  const rows = pageSize > 0 ? all.slice((page - 1) * pageSize, page * pageSize) : all;
  updateFilterTip(total);
  if (!rows.length) {
    body.innerHTML = `<tr><td colspan="11" class="empty">${filterActive() ? '没有符合筛选条件的学生机' : '暂无学生机连接，客户端启动后自动出现在此列表'}</td></tr>`;
    updateSortIcons();
    renderPager(total, pages);
    return;
  }
  body.innerHTML = rows.map(s => `
    <tr data-id="${s.id}">
      <td class="col-chk"><input type="checkbox" class="chk row-chk" data-id="${s.id}" ${s.online ? '' : 'title="该机当前离线，下发后上线即生效"'} /></td>
      <td class="ellip" title="${esc(s.name || '')}">${esc(s.name || '-')}</td>
      <td class="id-cell ellip" title="${s.id}">${shortID(s.id)}</td>
      <td>${esc(s.ip || '-')}</td>
      <td><span class="dot ${s.online ? 'on' : 'off'}"></span>${s.online ? '在线' : '离线'}</td>
      <td>
        <select class="select mode-sel" data-id="${s.id}">
          <option value="default" ${s.mode === 'default' ? 'selected' : ''}>跟随全局</option>
          <option value="block_all" ${s.mode === 'block_all' ? 'selected' : ''}>单独封禁</option>
          <option value="allow_all" ${s.mode === 'allow_all' ? 'selected' : ''}>单独放行</option>
        </select>
      </td>
      <td>${verCell(s)}</td>
      <td><span class="badge ${s.group ? 'accent' : 'muted'}" title="${esc(s.group || '未分组')}">${esc(s.group || '未分组')}</span></td>
      <td><button class="btn xs seat-btn ${s.row ? '' : ''}" data-id="${s.id}" title="点击设置座位（行,列）">${s.row ? s.row + '-' + s.col : '未排位'}</button></td>
      <td class="ts-cell" data-id="${s.id}" style="color:var(--muted);font-size:12px;">${timeAgo(s.last_seen)}</td>
      <td>
        <div class="ops">
          <button class="btn xs" data-act="wake" data-id="${s.id}" title="远程开机（Wake-on-LAN）">开机</button>
          <button class="btn xs" data-act="shutdown" data-id="${s.id}" title="远程关机">关机</button>
          <button class="btn xs" data-act="reboot" data-id="${s.id}" title="远程重启">重启</button>
          <button class="btn xs danger row-del" data-id="${s.id}" title="删除该机的服务端记录">删除</button>
        </div>
      </td>
    </tr>`).join('');
  updateSortIcons();
  body.querySelectorAll('.row-chk').forEach(chk => chk.addEventListener('change', () => {
    chk.checked ? selected.add(chk.dataset.id) : selected.delete(chk.dataset.id);
    syncSelection();
  }));
  body.querySelectorAll('.mode-sel').forEach(sel => sel.addEventListener('change', async () => {
    try {
      const d2 = await setMode([sel.dataset.id], sel.value);
      toast('已下发：' + d2.updated + ' 台 → ' + MODE_LABEL[sel.value], true);
    } catch (e) {
      toast('设置失败：' + e.message, false);
      lastSig = '';
      loadStudents();
    }
  }));
  body.querySelectorAll('.seat-btn').forEach(btn => btn.addEventListener('click', () => editSeat(btn.dataset.id)));
  body.querySelectorAll('.ops .btn[data-act]').forEach(btn => btn.addEventListener('click', () => runPowerAction(btn.dataset.act, [btn.dataset.id])));
  body.querySelectorAll('.row-del').forEach(btn => btn.addEventListener('click', () => deleteStudents([btn.dataset.id])));
  renderPager(total, pages);
}
function renderPager(total, pages) {
  $('pagerInfo').textContent = total ? `共 ${total} 台 · 第 ${page}/${pages} 页` : '没有符合条件的学生机';
  $('pageFirst').disabled = $('pagePrev').disabled = page <= 1;
  $('pageNext').disabled = $('pageLast').disabled = page >= pages;
  let start = Math.max(1, page - 3), end = Math.min(pages, start + 6);
  start = Math.max(1, end - 6);
  let html = '';
  for (let i = start; i <= end; i++) html += `<button type="button" data-page="${i}" class="${i === page ? 'on' : ''}">${i}</button>`;
  $('pageNums').innerHTML = html;
}
function gotoPage(p) { page = Math.max(1, p); renderStudents(lastList); syncSelection(); }

// 机房布局视图
function renderLayout(list) {
  const box = $('layoutGrid');
  const rows = sortStudents(visibleStudents(list || lastList || []));
  if (!rows.length) {
    box.innerHTML = '<div class="empty-state">暂无学生机</div>';
    $('layoutPending').innerHTML = '';
    updateScreenFrames();
    return;
  }
  const sortBy = $('scrSort') ? $('scrSort').value : 'seat';
  // 按「座位」= 真实机房布局（行 × 列，空位保留）；其它排序 = 按分组平铺，便于按名字/IP 找机器
  if (sortBy !== 'seat') {
    const cmp = {
      name: (a, b) => (a.name || '').localeCompare(b.name || '', 'zh-Hans-CN', {numeric: true}),
      ip: (a, b) => (a.ip || '').localeCompare(b.ip || '', undefined, {numeric: true}),
      group: (a, b) => (rankOf(a.group) - rankOf(b.group)) || (a.name || '').localeCompare(b.name || '', 'zh-Hans-CN'),
      updated: (a, b) => (scrFrames[b.id]?.updated || '').localeCompare(scrFrames[a.id]?.updated || ''),
    }[sortBy];
    if (cmp) rows.sort(cmp);
    const cols = roomConfigOf($('layoutRoom').value || '').cols || DefaultLayoutCols;
    box.innerHTML = `<div class="layout-group"><div class="layout-group-title">按${esc($('scrSort').selectedOptions[0].textContent.replace('按',''))}排列 <span>${rows.length} 台</span></div>
      <div class="layout-scroll"><div class="seat-grid" style="grid-template-columns:repeat(${cols},minmax(94px,1fr));">${rows.map((s, i) => seatHTML(s, Math.floor(i / cols) + 1, (i % cols) + 1, s.group || '')).join('')}</div></div></div>`;
    $('layoutPending').innerHTML = '';
    updateScreenFrames();
    syncSelection();
    return;
  }
  const roomList = [], byGroup = new Map();
  rows.forEach(s => {
    const g = s.group || '';
    if (!byGroup.has(g)) { byGroup.set(g, []); roomList.push(g); }
    byGroup.get(g).push(s);
  });
  let html = '', pending = [];
  roomList.forEach(g => {
    const arr = byGroup.get(g);
    const cfg = roomConfigOf(g);
    const cols = cfg.cols || DefaultLayoutCols;
    const cfgRows = cfg.rows || 0;
    const seated = arr.filter(s => s.row > 0 && s.col > 0);
    const unseated = arr.filter(s => !(s.row > 0 && s.col > 0));
    pending = pending.concat(unseated);
    const need = Math.ceil(arr.length / cols);
    // 已排位机器的最大行列（自动排位可能用了与当前布局不同的列数，渲染时必须容纳它们）
    let maxRow = 0, maxCol = 0;
    seated.forEach(s => { if (s.row > maxRow) maxRow = s.row; if (s.col > maxCol) maxCol = s.col; });
    const gridCols = Math.max(cols, maxCol, 1);
    const totalRows = Math.max(cfgRows, need, maxRow, 1);
    const seatMap = new Map();
    seated.forEach(s => seatMap.set(s.row + '-' + s.col, s));
    html += `<div class="layout-group" data-group="${esc(g)}">
      <div class="layout-group-title">${esc(g || '未分组')}
        <span>${arr.length} 台 · 已排位 ${seated.length} 台 · ${gridCols} 列 × ${totalRows} 排</span>
      </div>
      <div class="layout-scroll"><div class="seat-grid" style="grid-template-columns:repeat(${gridCols},minmax(94px,1fr));">`;
    for (let r = 1; r <= totalRows; r++) {
      for (let c = 1; c <= gridCols; c++) {
        const s = seatMap.get(r + '-' + c);
        html += s ? seatHTML(s, r, c, g) : `<div class="seat empty" data-row="${r}" data-col="${c}" data-group="${esc(g)}"><span>${r}-${c}</span></div>`;
      }
    }
    html += '</div></div></div>';
  });
  box.innerHTML = html;
  $('layoutPending').innerHTML = pending.length
    ? `<div class="layout-group-title">待排位 <span>${pending.length} 台未安排座位</span></div>
       <div class="pending-list">${pending.map(s => `
         <div class="pending-item">
           <input type="checkbox" class="chk seat-chk" data-id="${s.id}" ${selected.has(s.id) ? 'checked' : ''} />
           <span title="${esc(s.name || '')}">${esc(s.name || shortID(s.id))}</span>
           <span class="seat-meta">${esc(s.ip || '-')}</span>
         </div>`).join('')}</div>`
    : '';
  updateScreenFrames();
}
function seatHTML(s, r, c, group) {
  const on = selected.has(s.id);
  const name = s.name || shortID(s.id);
  const tip = `${name}｜${s.ip || '-'}｜${MODE_LABEL[s.mode] || s.mode}｜MAC ${s.mac || '无'}`;
  const f = scrOn ? scrFrames[s.id] : null;
  return `<div class="seat draggable ${on ? 'sel' : ''} ${s.online ? '' : 'off'}" data-id="${s.id}" data-row="${r}" data-col="${c}" data-group="${esc(group || '')}" draggable="true" title="${esc(tip)}">
    <div class="seat-top">
      <input type="checkbox" class="chk seat-chk" data-id="${s.id}" ${on ? 'checked' : ''} draggable="false" />
      <span class="seat-no">${r}-${c}</span>
      <span class="dot ${s.online ? 'on' : 'off'}" title="${s.online ? '在线' : '离线'}"></span>
    </div>
    <div class="seat-thumb">
      <img alt="" data-id="${s.id}" style="display:${f && f.url ? 'block' : 'none'};" ${f && f.url ? `src="${f.url}"` : ''} />
      <span class="ph" style="${f && f.url ? 'display:none' : ''}">${s.online ? (scrOn ? '等待画面…' : '在线 · 未监测') : '离线'}</span>
    </div>
    <div class="seat-name" title="${esc(tip)}">${esc(name)}</div>
  </div>`;
}
function setView(mode) {
  viewMode = mode;
  $('viewListBox').style.display = mode === 'list' ? '' : 'none';
  $('viewGridBox').style.display = mode === 'grid' ? '' : 'none';
  $('viewList').classList.toggle('on', mode === 'list');
  $('viewGrid').classList.toggle('on', mode === 'grid');
  $('stuListTitle').textContent = mode === 'grid' ? '机房布局 · 屏幕监测' : '学生机列表';
  $('filterBar').style.display = mode === 'grid' ? 'none' : '';
  if (mode === 'grid') {
    renderLayout(lastList);
    if (activeView === 'students') ensureScreenMonitor(); // 进入机房布局自动开始监测
  } else {
    if (activeView === 'students' && scrOn) stopScreens(true); // 列表视图不抓屏
    renderStudents(lastList);
  }
  syncSelection();
  if (activeView === 'students') {
    const h = mode === 'grid' ? '#grid' : '#students';
    if (location.hash !== h) history.replaceState(null, '', h);
  }
}
async function layoutOp(payload) {
  const d = await api('/api/students/layout', {method: 'POST', body: JSON.stringify(payload)});
  lastSig = '';
  await loadStudents();
  return d;
}
async function editSeat(id) {
  const s = (lastList || []).find(x => x.id === id);
  if (!s) return;
  const cur = s.row ? `${s.row},${s.col}` : '';
  const v = prompt(`设置「${s.name || shortID(id)}」的座位\n格式“行,列”（如 3,5；4 排 12 列时列最大为 12）\n留空表示清除座位`, cur);
  if (v === null) return;
  const t = v.trim();
  if (!t) {
    try { await layoutOp({action: 'set', ids: [id], row: 0, col: 0}); toast('已清除该机座位', true); }
    catch (e) { toast('清除座位失败：' + e.message, false); }
    return;
  }
  const m = t.match(/^(\d+)\s*[,，\-—x×\s]\s*(\d+)$/);
  if (!m) return toast('座位格式无效，请按“行,列”输入（如 3,5）', false);
  const row = parseInt(m[1], 10), col = parseInt(m[2], 10);
  if (row < 1 || col < 1 || row > 64 || col > 64) return toast('座位超出范围（1~64）', false);
  try { await layoutOp({action: 'set', ids: [id], row, col}); toast('已设置座位：' + row + '-' + col, true); }
  catch (e) { toast('设置座位失败：' + e.message, false); }
}
async function deleteStudents(ids) {
  if (!ids || !ids.length) return;
  const names = ids.map(id => { const s = lastList.find(x => x.id === id); return s ? (s.name || shortID(id)) : shortID(id); });
  const msg = names.length === 1
    ? `确定删除「${names[0]}」的服务端记录？\n（只清除名册条目，该机客户端不受影响；它下次上线会自动重新出现。）`
    : `确定删除选中的 ${names.length} 台学生机记录？\n（只清除名册条目，这些机器的客户端不受影响；它们下次上线会自动重新出现。）`;
  if (!confirm(msg)) return;
  try {
    const d = await api('/api/students/delete', {method: 'POST', body: JSON.stringify({ids})});
    toast('已删除 ' + d.deleted + ' 条学生机记录', true);
    ids.forEach(id => selected.delete(id));
    lastSig = '';
    await loadStudents();
    syncSelection();
  } catch (e) { toast('删除失败：' + e.message, false); }
}
function syncSelection() {
  const rows = $('stuBody').querySelectorAll('tr[data-id]');
  let total = 0, checked = 0;
  rows.forEach(tr => {
    const chk = tr.querySelector('.row-chk');
    if (!chk) return;
    total++;
    const on = selected.has(tr.dataset.id);
    if (on) checked++;
    chk.checked = on;
    tr.classList.toggle('sel-row', on);
  });
  $('layoutGrid').querySelectorAll('.seat[data-id]').forEach(cell => {
    const on = selected.has(cell.dataset.id);
    const chk = cell.querySelector('.seat-chk');
    if (chk) chk.checked = on;
    cell.classList.toggle('sel', on);
  });
  $('layoutPending').querySelectorAll('.seat-chk').forEach(chk => { chk.checked = selected.has(chk.dataset.id); });
  const all = $('selAll');
  all.checked = total > 0 && checked === total;
  all.indeterminate = checked > 0 && checked < total;
  $('selCount').textContent = selected.size;
  $('execSelCount').textContent = selected.size + ' 台';
  $('powerSelCount').textContent = selected.size + ' 台';
  $('bulkBar').classList.toggle('show', selected.size > 0);
}
$('selAll').addEventListener('change', () => {
  const on = $('selAll').checked;
  sortStudents(visibleStudents(lastList)).forEach(s => on ? selected.add(s.id) : selected.delete(s.id));
  syncSelection();
});
$('selClear').addEventListener('click', () => { selected.clear(); syncSelection(); });
$('selDelete').addEventListener('click', () => deleteStudents([...selected]));
document.querySelectorAll('#bulkBar button[data-mode]').forEach(btn => btn.addEventListener('click', async () => {
  const ids = [...selected];
  if (!ids.length) return;
  btn.disabled = true;
  try {
    const d = await setMode(ids, btn.dataset.mode);
    toast('已下发：' + d.updated + ' 台 → ' + MODE_LABEL[btn.dataset.mode], true);
    selected.clear();
    syncSelection();
  } catch (e) { toast('批量设置失败：' + e.message, false); }
  finally { btn.disabled = false; }
}));
async function setMode(ids, mode) {
  const d = await api('/api/students/mode', {method: 'POST', body: JSON.stringify({ids, mode})});
  lastSig = '';
  return d;
}
async function groupOp(op, name, newName) {
  const d = await api('/api/groups', {method: 'POST', body: JSON.stringify({op, name, new_name: newName || ''})});
  lastSig = '';
  if (d.groups) setGroups(d.groups);
  return d;
}
$('groupAdd').addEventListener('click', async () => {
  const name = $('groupNew').value.trim();
  if (!name) return toast('请输入分组名称', false);
  try {
    await groupOp('create', name);
    $('groupNew').value = '';
    $('groupFilter').value = name;
    groupFilter = name;
    renderStudents(lastList);
    syncSelection();
    toast('已新建分组「' + name + '」', true);
  } catch (e) { toast('新建失败：' + e.message, false); }
});
$('groupRename').addEventListener('click', async () => {
  const from = $('groupFilter').value;
  if (!from) return toast('请先在上方选择要重命名的分组', false);
  const to = $('groupNew').value.trim();
  if (!to) return toast('请在输入框中填写新名称', false);
  try {
    await groupOp('rename', from, to);
    $('groupNew').value = '';
    $('groupFilter').value = to;
    groupFilter = to;
    renderStudents(lastList);
    syncSelection();
    toast('分组已重命名为「' + to + '」', true);
  } catch (e) { toast('重命名失败：' + e.message, false); }
});
$('groupDel').addEventListener('click', async () => {
  const name = $('groupFilter').value;
  if (!name) return toast('请先在上方选择要删除的分组', false);
  if (!confirm('删除分组「' + name + '」？该组学生机将回到"未分组"，不会丢失。')) return;
  try {
    await groupOp('delete', name);
    groupFilter = '';
    renderStudents(lastList);
    syncSelection();
    toast('分组已删除', true);
  } catch (e) { toast('删除失败：' + e.message, false); }
});
$('groupFilter').addEventListener('change', () => {
  groupFilter = $('groupFilter').value;
  page = 1;
  renderStudents(lastList);
  renderLayout(lastList);
  syncSelection();
});
function applyFilters() {
  filters.keyword = $('filterKeyword').value;
  filters.online = $('filterOnline').value;
  filters.mode = $('filterMode').value;
  filters.seat = $('filterSeat').value;
  page = 1;
  renderStudents(lastList);
  renderLayout(lastList);
  syncSelection();
}
$('filterKeyword').addEventListener('input', applyFilters);
$('filterOnline').addEventListener('change', applyFilters);
$('filterMode').addEventListener('change', applyFilters);
$('filterSeat').addEventListener('change', applyFilters);
$('filterReset').addEventListener('click', () => {
  $('filterKeyword').value = ''; $('filterOnline').value = ''; $('filterMode').value = ''; $('filterSeat').value = '';
  groupFilter = ''; $('groupFilter').value = '';
  applyFilters();
  toast('已重置筛选条件', true);
});
$('pageSize').addEventListener('change', () => { pageSize = parseInt($('pageSize').value, 10) || 0; page = 1; renderStudents(lastList); syncSelection(); });
$('pageNums').addEventListener('click', e => { const b = e.target.closest('button[data-page]'); if (b) gotoPage(parseInt(b.dataset.page, 10)); });
$('pageFirst').addEventListener('click', () => gotoPage(1));
$('pagePrev').addEventListener('click', () => gotoPage(page - 1));
$('pageNext').addEventListener('click', () => gotoPage(page + 1));
$('pageLast').addEventListener('click', () => gotoPage(1e9));
$('groupAssignBtn').addEventListener('click', async () => {
  const ids = [...selected];
  if (!ids.length) return toast('请先勾选学生机', false);
  const g = $('groupAssign').value;
  try {
    const d = await api('/api/students/group', {method: 'POST', body: JSON.stringify({ids, group: g})});
    if (d.groups) setGroups(d.groups);
    lastSig = '';
    selected.clear();
    await loadStudents();
    toast('已把 ' + d.updated + ' 台学生机' + (g ? '移入「' + g + '」' : '移出分组'), true);
  } catch (e) { toast('分组分配失败：' + e.message, false); }
});
$('viewList').addEventListener('click', () => setView('list'));
$('viewGrid').addEventListener('click', () => setView('grid'));

async function saveLayoutConfig() {
  const room = currentRoom();
  try {
    const d = await api('/api/students/layout', {method: 'POST', body: JSON.stringify({action: 'config', group: room, cols: layoutCols(), rows: layoutRows()})});
    $('layoutCols').value = d.cols;
    $('layoutRows').value = d.rows;
    if (room) roomLayouts[room] = {cols: d.cols, rows: d.rows};
    else defaultLayout = {cols: d.cols, rows: d.rows};
    updateLayoutTip();
    renderLayout(lastList);
    toast(room ? `已保存机房「${room}」的布局：每行 ${d.cols} 台${d.rows ? ' × ' + d.rows + ' 排' : ''}` : `已保存默认布局：每行 ${d.cols} 台${d.rows ? ' × ' + d.rows + ' 排' : ''}`, true);
  } catch (e) { toast('保存布局参数失败：' + e.message, false); }
}
$('layoutCols').addEventListener('change', saveLayoutConfig);
$('layoutRows').addEventListener('change', saveLayoutConfig);
$('layoutSave').addEventListener('click', saveLayoutConfig);
$('layoutRoom').addEventListener('change', () => { syncRoomInputs(); updateLayoutTip(); renderLayout(lastList); });
function layoutTargets() {
  const room = currentRoom();
  const all = lastList || [];
  if (room) return all.filter(s => (s.group || '') === room);
  return visibleStudents(all);
}
$('layoutAuto').addEventListener('click', async () => {
  const ids = layoutTargets().map(s => s.id);
  if (!ids.length) return toast('当前没有可排位的学生机', false);
  const cols = layoutCols(), rows = layoutRows(), sort = $('layoutSort').value, room = currentRoom();
  const sortWord = sort === 'ip' ? '按 IP 地址' : (sort === 'name' ? '按机器名' : '按登记顺序');
  const cap = rows > 0 ? rows * cols : 0;
  const tip = rows > 0 ? `每行 ${cols} 台 × ${rows} 排（容量 ${cap} 台）` : `每行 ${cols} 台（行数按人数自动）`;
  if (cap && ids.length > cap) {
    if (!confirm(`当前 ${ids.length} 台，按${tip}只能放下 ${cap} 台，多出的 ${ids.length - cap} 台将不排位。继续？`)) return;
  } else if (!confirm(`按${tip}、${sortWord}排列当前 ${ids.length} 台学生机？\n（${room ? '机房「' + room + '」内' : ''}从第 1 排第 1 座开始）`)) return;
  try {
    const d = await layoutOp({action: 'auto', ids, cols, rows, sort});
    toast('已排位 ' + d.placed + ' 台' + (d.unplaced ? '，' + d.unplaced + ' 台超出容量未排位' : '') + '（' + sortWord + '）', true);
  } catch (e) { toast('自动排位失败：' + e.message, false); }
});
$('layoutClear').addEventListener('click', async () => {
  const ids = layoutTargets().filter(s => s.row > 0).map(s => s.id);
  if (!ids.length) return toast('当前没有已排位的学生机', false);
  if (!confirm(`清除当前 ${ids.length} 台学生机的座位？`)) return;
  try { const d = await layoutOp({action: 'clear', ids}); toast('已清除 ' + d.updated + ' 台的座位', true); }
  catch (e) { toast('清空座位失败：' + e.message, false); }
});
$('viewGridBox').addEventListener('change', e => {
  const chk = e.target.closest('.seat-chk');
  if (!chk) return;
  chk.checked ? selected.add(chk.dataset.id) : selected.delete(chk.dataset.id);
  syncSelection();
});
function clearDropHints() { $('layoutGrid').querySelectorAll('.drop-target, .drop-bad').forEach(el => el.classList.remove('drop-target', 'drop-bad')); }
$('layoutGrid').addEventListener('dragstart', e => {
  const cell = e.target.closest('.seat[data-id]');
  if (!cell) return;
  dragId = cell.dataset.id;
  cell.classList.add('dragging');
  if (e.dataTransfer) { e.dataTransfer.effectAllowed = 'move'; try { e.dataTransfer.setData('text/plain', dragId); } catch (err) {} }
});
$('layoutGrid').addEventListener('dragend', e => {
  const cell = e.target.closest('.seat');
  if (cell) cell.classList.remove('dragging');
  clearDropHints(); dragId = '';
});
$('layoutGrid').addEventListener('dragover', e => {
  const cell = e.target.closest('.seat');
  if (!cell || !dragId) return;
  e.preventDefault();
  if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
  clearDropHints();
  const src = (lastList || []).find(s => s.id === dragId);
  if (src) cell.classList.add((src.group || '') === (cell.dataset.group || '') ? 'drop-target' : 'drop-bad');
});
$('layoutGrid').addEventListener('dragleave', e => {
  const cell = e.target.closest('.seat');
  if (cell) cell.classList.remove('drop-target', 'drop-bad');
});
$('layoutGrid').addEventListener('drop', async e => {
  const cell = e.target.closest('.seat');
  if (!cell || !dragId) return;
  e.preventDefault();
  const id = dragId; dragId = ''; clearDropHints();
  const row = parseInt(cell.dataset.row, 10), col = parseInt(cell.dataset.col, 10);
  if (!row || !col) return;
  const src = (lastList || []).find(s => s.id === id);
  if (src && (src.group || '') !== (cell.dataset.group || '')) return toast('只能在同一机房内拖动座位（座位号按机房独立编号）', false);
  try {
    await layoutOp({action: 'move', id, row, col});
    toast(`已把「${src ? (src.name || shortID(id)) : id}」移到 ${row}-${col}`, true);
  } catch (err) { toast('移动座位失败：' + err.message, false); }
});
$('viewGridBox').addEventListener('click', e => {
  const btn = e.target.closest('button[data-act]');
  if (btn) { runPowerAction(btn.dataset.act, [btn.dataset.id]); return; }
  const cell = e.target.closest('.seat[data-id]');
  if (cell && !e.target.closest('input,button')) {
    const id = cell.dataset.id;
    if (selected.has(id)) selected.delete(id); else selected.add(id);
    syncSelection();
  }
});
// 座位卡：双击打开远程监控大图（监测中），右键弹出操作菜单
$('layoutGrid').addEventListener('dblclick', e => {
  const cell = e.target.closest('.seat[data-id]');
  if (!cell || e.target.closest('input,button')) return;
  const id = cell.dataset.id;
  if (scrOn && scrIds.includes(id)) { openScreenModal(id); return; }
  toast(scrOn ? '该学生机不在当前监测范围内' : '请先点击「开始监测」', false);
});
$('layoutGrid').addEventListener('contextmenu', e => {
  const cell = e.target.closest('.seat[data-id]');
  if (!cell) return;
  e.preventDefault();
  const id = cell.dataset.id;
  // 右键时顺带选中该机（取消其它），让菜单操作目标明确
  if (!selected.has(id)) { selected.clear(); selected.add(id); syncSelection(); }
  openCtxMenu(id, e.clientX, e.clientY);
});
async function runPowerAction(act, ids) {
  const word = act === 'wake' ? '远程开机' : (act === 'reboot' ? '远程重启' : '远程关机');
  try {
    if (act === 'wake') await doWake(ids);
    else if (act === 'reboot') await doPowerAction(ids, 'reboot');
    else await doPowerAction(ids, 'shutdown');
  } catch (e) { toast(word + '失败：' + e.message, false); }
}

// ---- 远程电源管理 ----
const macEdits = {};
let powerSig = '';
function renderPowerTable() {
  const list = lastList || [];
  const sig = JSON.stringify(list.map(s => [s.id, s.mac || '', s.online]));
  if (sig === powerSig) return;
  powerSig = sig;
  const body = $('powerBody');
  if (!list.length) { body.innerHTML = '<tr><td colspan="5" class="empty">暂无学生机</td></tr>'; return; }
  body.innerHTML = list.map(s => {
    const mac = macEdits[s.id] !== undefined ? macEdits[s.id] : (s.mac || '');
    return `<tr data-id="${s.id}">
      <td class="ellip" title="${esc(s.name || '')}">${esc(s.name || '-')}</td>
      <td>${esc(s.ip || '-')}</td>
      <td><span class="dot ${s.online ? 'on' : 'off'}"></span>${s.online ? '在线' : '离线'}</td>
      <td><input class="mac-in" data-id="${s.id}" value="${esc(mac)}" placeholder="AA:BB:CC:DD:EE:FF" /></td>
      <td><div class="ops">
        <button class="btn xs" data-act="save" data-id="${s.id}">保存MAC</button>
        <button class="btn xs" data-act="wake" data-id="${s.id}">开机</button>
        <button class="btn xs danger" data-act="shutdown" data-id="${s.id}">关机</button>
      </div></td>
    </tr>`;
  }).join('');
}
function collectMacs() {
  const out = {};
  $('powerBody').querySelectorAll('.mac-in').forEach(inp => { const v = inp.value.trim(); if (v) out[inp.dataset.id] = v; });
  return out;
}
function renderPowerResults(results) {
  const box = $('powerResult');
  if (!results || !results.length) { box.innerHTML = ''; return; }
  box.innerHTML = results.map(r => `<div class="power-item ${r.ok ? 'ok' : 'err'}">
    <span class="nm">${esc(r.name || r.id || '手动指定')}</span>
    ${r.mac ? `<span class="mac">${esc(r.mac)}</span>` : ''}
    <span>${esc(r.msg || '')}</span></div>`).join('');
}
async function doWake(ids, rawMAC) {
  const d = await api('/api/power/wake', {method: 'POST', body: JSON.stringify({ids, macs: collectMacs(), mac: rawMAC || '', broadcast: $('powerBcast').value.trim()})});
  renderPowerResults(d.results || []);
  toast('魔术包已发送 ' + d.sent + '/' + d.total + ' 台', d.sent > 0);
  lastSig = '';
  loadStudents();
}
async function doPowerAction(ids, kind) {
  const word = kind === 'reboot' ? '重启' : '关机';
  let delay = parseInt($('powerDelay').value, 10);
  if (isNaN(delay) || delay < 0) delay = 0;
  if (delay > 600) delay = 600;
  const force = $('powerForce').checked;
  if (!confirm(`确定对 ${ids.length} 台学生机执行远程${word}？`)) return;
  const d = await api('/api/power/action', {method: 'POST', body: JSON.stringify({ids, kind, delay, force})});
  const skip = d.skipped ? '，跳过离线 ' + d.skipped + ' 台' : '';
  toast('已下发远程' + word + '：' + d.targets + ' 台（' + delay + ' 秒后执行）' + skip, true);
  loadExecTasks();
}
$('powerWake').addEventListener('click', async () => {
  const ids = [...selected]; if (!ids.length) return toast('请先在学生机列表勾选目标机器', false);
  try { await doWake(ids); } catch (e) { toast('远程开机失败：' + e.message, false); }
});
$('powerShutdown').addEventListener('click', async () => {
  const ids = [...selected]; if (!ids.length) return toast('请先在学生机列表勾选目标机器', false);
  try { await doPowerAction(ids, 'shutdown'); } catch (e) { toast('远程关机失败：' + e.message, false); }
});
$('powerReboot').addEventListener('click', async () => {
  const ids = [...selected]; if (!ids.length) return toast('请先在学生机列表勾选目标机器', false);
  try { await doPowerAction(ids, 'reboot'); } catch (e) { toast('远程重启失败：' + e.message, false); }
});
$('powerWakeRaw').addEventListener('click', async () => {
  const mac = $('powerRawMAC').value.trim(); if (!mac) return toast('请填写要唤醒的 MAC 地址', false);
  try { await doWake([], mac); } catch (e) { toast('远程开机失败：' + e.message, false); }
});
$('powerBody').addEventListener('input', e => { const inp = e.target.closest('.mac-in'); if (inp) macEdits[inp.dataset.id] = inp.value; });
$('powerBody').addEventListener('click', async e => {
  const btn = e.target.closest('button[data-act]');
  if (!btn) return;
  const id = btn.dataset.id, act = btn.dataset.act;
  if (act === 'save') {
    const inp = $('powerBody').querySelector('.mac-in[data-id="' + id + '"]');
    const mac = inp ? inp.value.trim() : '';
    try {
      await api('/api/students/mac', {method: 'POST', body: JSON.stringify({id, mac})});
      toast(mac ? '已保存 MAC：' + mac : '已清除手动 MAC（改用客户端上报值）', true);
      lastSig = ''; await loadStudents();
    } catch (err) { toast('保存失败：' + err.message, false); }
    return;
  }
  if (act === 'wake') { try { await doWake([id]); } catch (err) { toast('远程开机失败：' + err.message, false); } return; }
  if (act === 'shutdown') { try { await doPowerAction([id], 'shutdown'); } catch (err) { toast('远程关机失败：' + err.message, false); } }
});

