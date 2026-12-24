/*
 * url-block 管理页脚本 —— process.js —— 进程黑名单 / 白名单 / 开放模式
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 进程名单（黑名单 / 白名单） ====================
let blacklist = [];
let blacklistDisabled = new Set(); // 名单内被取消勾选（停用）的条目：保留在名单里但不拦截、不下发
let systemProcs = [];
let procMode = 'blacklist';
let procHiddenSys = 0;
let procRenderedSig = '';
let procSummary = [], procSelected = '', procDetailRows = [];
let procSelStudents = new Set();
let procSearchTimer = null;
$('procShowSys').checked = localStorage.getItem('urlblock_proc_show_sys') === '1';

function procModeListLabel(m) { return m === 'whitelist' ? '白名单' : m === 'open' ? '开放模式' : '黑名单'; }
function setProcModeUI(m) {
  procMode = (m === 'whitelist' || m === 'open') ? m : 'blacklist';
  const wl = procMode === 'whitelist';
  const op = procMode === 'open';
  document.querySelectorAll('#procModeSeg button').forEach(b => b.classList.toggle('on', b.dataset.mode === procMode));
  $('procH2').textContent = op ? '进程开放模式' : wl ? '进程白名单' : '进程黑名单';
  $('procDesc').textContent = op
    ? '全部放行，不结束任何进程（名单保留）'
    : wl
    ? '仅放行名单内进程，其余自动结束（系统进程列表默认放行）'
    : '命中名单的进程自动结束（系统关键进程受保护）';
  $('procModeHint').textContent = op
    ? '全部放行，不结束任何进程'
    : wl
    ? '仅放行名单内进程，其余进程自动结束'
    : '结束名单内进程，其余正常运行';
  $('procBlInput').placeholder = wl
    ? '允许运行的进程名如 chrome.exe，或关键字 kw:teach（回车添加）'
    : '进程名如 chrome.exe，或关键字 kw:game（回车添加）';
  $('procBlAdd').textContent = wl ? '加入白名单' : op ? '加入名单' : '加入黑名单';
  $('procBlHint').innerHTML = op
    ? '当前为<b>开放模式</b>：学生机上<b>不结束任何进程</b>，名单与系统进程列表仅作记录。切回黑名单 / 白名单后立即恢复管控（名单内容与勾选状态保持不变）。'
    : wl
    ? '修改后立即下发，客户端每 2 秒检查一次并结束<b>不在白名单内</b>的进程（系统关键进程与上方系统进程列表默认放行）。支持<b>进程名</b>（<code>chrome.exe</code>）与<b>关键字</b>（<code>kw:teach</code>，包含即放行，至少 2 个字符）。<b>只有勾选「启用」的条目才会放行</b>，取消勾选 = 暂时不生效；<b>启用条目为空时会结束除系统进程外的全部进程，请谨慎使用。</b>'
    : '修改后立即下发，客户端每 2 秒检查一次并结束命中进程。支持<b>进程名</b>（<code>chrome.exe</code> 精确匹配）与<b>关键字</b>（<code>kw:game</code>，进程名包含即命中，至少 2 个字符）；系统关键进程与客户端自身受保护。<b>只有勾选「启用」的条目才会拦截</b>，取消勾选只是暂时停用（条目仍保留在名单里，重新勾选即恢复）。';
  procRenderedSig = '';
  setBlacklistLocal(blacklist, [...blacklistDisabled]);
  renderProcDetail();
  if (activeView === 'process') $('pageTitle').textContent = op ? '进程开放模式' : wl ? '进程白名单' : '进程黑名单';
  refreshPolicyStrips();
}
function setBlacklistLocal(list, disabled) {
  blacklist = list || [];
  if (disabled !== undefined) blacklistDisabled = new Set(disabled || []);
  // 只保留仍在名单里的停用项（条目被移出后勾选状态没有意义）
  blacklistDisabled = new Set([...blacklistDisabled].filter(n => blacklist.includes(n)));
  const wl = procMode === 'whitelist';
  const op = procMode === 'open';
  const total = blacklist.length;
  const on = blacklist.filter(n => !blacklistDisabled.has(n)).length;
  $('navProcCount').textContent = op ? '开放' : on;
  $('ovProcs').textContent = op ? '全部放行' : on;
  $('ovProcsFoot').textContent = op ? '开放模式 · 不结束任何进程' : (total !== on ? `已启用 ${on} / ${total} 条 · ${total - on} 条未勾选` : '随规则实时下发');
  $('procBlCount').textContent = op ? '全部放行' : `${on} / ${total} 个`;
  $('procBlCount').className = 'badge ' + (op ? 'ok' : wl ? 'accent' : 'danger');
  const info = $('procBlInfo');
  if (info) info.textContent = (op || !total) ? '' : `已启用 ${on} / ${total} 条` + (total - on ? `（${total - on} 条未勾选）` : '');
  const selAll = $('procBlSelAll');
  if (selAll) {
    selAll.disabled = op || !total;
    selAll.checked = total > 0 && on === total;
    selAll.indeterminate = on > 0 && on < total;
  }
  const sig = procMode + '|' + JSON.stringify(blacklist) + '|' + JSON.stringify([...blacklistDisabled].sort());
  if (sig === procRenderedSig) return;
  procRenderedSig = sig;
  const box = $('procBlList');
  box.innerHTML = blacklist.length
    ? blacklist.map(n => {
        const off = blacklistDisabled.has(n);
        const kw = n.startsWith('kw:');
        const tip = wl
          ? (kw ? '关键字白名单：进程名包含该词即放行' : '进程名精确匹配（白名单放行）')
          : (kw ? '关键字黑名单：进程名包含该词即结束' : '进程名精确匹配');
        return `<div class="rule-row${off ? ' off' : ''}">
          <input type="checkbox" class="chk proc-bl-chk" data-name="${esc(n)}" ${off ? '' : 'checked'} title="${off ? '未勾选：暂不拦截（重新勾选即恢复）' : '已启用：生效拦截'}" />
          <span class="badge ${kw ? 'muted' : 'danger'} rule-kind">${kw ? '关键字' : '进程名'}</span>
          <span class="rule-pat" title="${tip}：${esc(n)}">${esc(n)}</span>
          <div class="ops"><button class="btn xs danger proc-bl-del" type="button" data-name="${esc(n)}" title="${wl ? '移出白名单' : '移出黑名单'}">删除</button></div>
        </div>`;
      }).join('')
    : `<div class="empty-state">${op ? '开放模式：全部放行，不结束任何进程' : wl ? '白名单为空：除系统进程外全部进程都会被结束' : '黑名单为空：当前不封禁任何进程'}</div>`;
  box.querySelectorAll('.proc-bl-chk').forEach(c => c.addEventListener('change', () => {
    updateBlacklist(c.checked ? 'enable' : 'disable', [c.dataset.name]);
  }));
  box.querySelectorAll('.proc-bl-del').forEach(b => b.addEventListener('click', () => updateBlacklist('remove', [b.dataset.name])));
}
$('procBlSelAll').addEventListener('change', () => {
  if (!blacklist.length) return;
  const hasUnchecked = blacklist.some(n => blacklistDisabled.has(n));
  // 与网址规则列表一致：只要还有未勾选的就全部勾上（启用），否则全部取消（停用）
  updateBlacklist(hasUnchecked ? 'enable' : 'disable', blacklist.slice());
});
async function updateBlacklist(action, names) {
  try {
    const wl = procMode === 'whitelist';
    const d = await api('/api/processes/blacklist', {method: 'POST', body: JSON.stringify({action, names})});
    setBlacklistLocal(d.blacklist || [], d.blacklist_disabled || []);
    if (d.rejected && d.rejected.length) toast('部分未生效：' + d.rejected.join('、'), false);
    else {
      const label = wl ? '白名单' : '黑名单';
      const msg = action === 'remove' ? '已移出' + label
        : action === 'set' ? '已更新名单并下发'
        : action === 'enable' ? '已勾选启用并下发（立即生效）'
        : action === 'disable' ? '已取消勾选（暂不拦截，条目仍保留在名单里）'
        : '已加入' + label + '并下发';
      toast(msg, true);
    }
    await loadProcesses();
  } catch (e) { toast('操作失败：' + e.message, false); }
}
$('procBlAdd').addEventListener('click', () => {
  const v = $('procBlInput').value.trim();
  if (!v) return toast('请输入进程名', false);
  updateBlacklist('add', [v]).then(() => { $('procBlInput').value = ''; });
});
$('procBlInput').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); $('procBlAdd').click(); } });
async function switchProcMode(target) {
  if (target === procMode) return;
  const d = await api('/api/processes/blacklist', {method: 'POST', body: JSON.stringify({action: 'mode', mode: target, names: []})});
  if (d.blacklist) blacklist = d.blacklist;
  if (d.blacklist_disabled) blacklistDisabled = new Set(d.blacklist_disabled);
  setProcModeUI(d.mode || target);
  toast('已切换为' + (procMode === 'whitelist' ? '进程白名单' : procMode === 'open' ? '进程开放模式（全部放行）' : '进程黑名单') + '并下发', true);
  await loadProcesses();
}
document.querySelectorAll('#procModeSeg button').forEach(b => b.addEventListener('click', async () => {
  if (b.dataset.mode === procMode) return;
  if (b.dataset.mode === 'whitelist' && !confirm('切换为白名单模式：仅名单内进程允许运行，系统进程列表默认放行，其余进程将被结束。\n确定切换并立即下发？')) return;
  if (b.dataset.mode === 'open' && !confirm('切换为开放模式：学生机上不再结束任何进程（名单保留，切回后恢复）。\n确定切换并立即下发？')) return;
  try { await switchProcMode(b.dataset.mode); }
  catch (e) { toast('切换模式失败：' + e.message, false); }
}));

// ---- 系统进程清单（默认不在进程统计中显示，白名单模式下默认放行）----
function renderProcSysList() {
  const box = $('procSysList');
  if (!systemProcs.length) {
    box.innerHTML = '<div class="sys-empty">系统进程列表为空：下方统计将显示全部进程，白名单模式下也不再默认放行系统进程</div>';
    return;
  }
  box.innerHTML = systemProcs.map((n, i) => `<div class="sys-row">
    <span class="ord">${i + 1}</span>
    <span class="nm" title="${esc(n)}">${esc(n)}</span>
    <button class="btn xs" type="button" data-name="${esc(n)}" title="从系统进程清单移出">移出</button>
  </div>`).join('');
  box.querySelectorAll('button[data-name]').forEach(b => b.addEventListener('click', () => updateSystemProcs('remove', [b.dataset.name])));
}
function setSystemProcsLocal(list) {
  const next = list || [];
  const same = JSON.stringify(next) === JSON.stringify(systemProcs);
  systemProcs = next;
  $('procSysCount').textContent = systemProcs.length + ' 个';
  if (same) return;
  renderProcSysList();
  renderProcSysSelect();
}
function renderProcSysSelect() {
  const sel = $('procSysSelect');
  if (!sel) return;
  const opts = procSummary.map(it => it.name).filter(n => !systemProcs.includes(n));
  const sig = opts.join('|');
  if (sel.dataset.sig !== sig) {
    const cur = sel.value;
    sel.dataset.sig = sig;
    sel.innerHTML = '<option value="">' + (opts.length ? '从当前上报的进程中选择…' : '（当前无可选进程）') + '</option>'
      + opts.map(n => `<option value="${esc(n)}">${esc(n)}</option>`).join('');
    if (cur && opts.includes(cur)) sel.value = cur;
  }
  $('procSysSelectAdd').disabled = !sel.value;
}
async function updateSystemProcs(action, names) {
  try {
    const d = await api('/api/processes/system', {method: 'POST', body: JSON.stringify({action, names})});
    setSystemProcsLocal(d.system_processes || []);
    if (d.rejected && d.rejected.length) toast('部分未加入：' + d.rejected.join('、'), false);
    else {
      const msg = action === 'remove' ? '已从清单移出（恢复进程统计显示）'
        : action === 'reset' ? '已恢复默认系统进程清单'
        : '已排除进程统计（默认不在统计中显示）';
      toast(msg, true);
    }
    await loadProcesses();
  } catch (e) { toast('操作失败：' + e.message, false); }
}
$('procSysAdd').addEventListener('click', () => {
  const v = $('procSysInput').value.trim();
  if (!v) return toast('请输入进程名', false);
  updateSystemProcs('add', [v]).then(() => { $('procSysInput').value = ''; });
});
$('procSysInput').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); $('procSysAdd').click(); } });
$('procSysSelect').addEventListener('change', () => { $('procSysSelectAdd').disabled = !$('procSysSelect').value; });
$('procSysSelectAdd').addEventListener('click', () => {
  const v = $('procSysSelect').value;
  if (!v) return toast('请先选择要添加的进程', false);
  updateSystemProcs('add', [v]);
});
$('procSysReset').addEventListener('click', () => {
  if (!confirm('确定恢复默认系统进程列表？当前自定义的增删将被覆盖。')) return;
  updateSystemProcs('reset', []);
});
$('procShowSys').addEventListener('change', () => {
  localStorage.setItem('urlblock_proc_show_sys', $('procShowSys').checked ? '1' : '0');
  loadProcesses();
});

async function loadProcesses() {
  if (!authed) return;
  try {
    const q = ($('procSearch').value || '').trim();
    const showSys = $('procShowSys').checked;
    const d = await api('/api/processes/summary?q=' + encodeURIComponent(q) + (showSys ? '&include_system=1' : ''));
    procSummary = d.items || [];
    procHiddenSys = d.hidden_system || 0;
    if (d.process_mode && d.process_mode !== procMode) {
      if (d.blacklist) blacklist = d.blacklist;
      blacklistDisabled = new Set(d.blacklist_disabled || []);
      setProcModeUI(d.process_mode);
    } else if (d.blacklist) {
      setBlacklistLocal(d.blacklist, d.blacklist_disabled || []);
    }
    setSystemProcsLocal(d.system_processes || []);
    $('procHiddenInfo').textContent = (!showSys && procHiddenSys) ? `已隐藏 ${procHiddenSys} 个系统进程` : '';
    $('procUpdated').textContent = '最近上报 ' + timeAgo(d.updated);
    const stu = procStuSelected ? procStuRows.find(s => s.id === procStuSelected) : null;
    const names = (stu ? procSummary.filter(it => stu.procs.includes(it.name)) : procSummary).map(x => x.name);
    if (!procSelected || !names.includes(procSelected)) {
      procSelected = names.length ? names[0] : '';
      procSelStudents.clear();
    }
    renderProcSummary();
    await loadProcDetail();
    if (activeView === 'process') await loadProcStudents();
  } catch {}
}
// ---- 学生机进程概览（上方表）：每台学生机运行的进程 ----
let procStuRows = [], procStuPage = 1, procStuSelected = '';
const procStuPageSize = 20;
let procStuSearchTimer = null;
async function loadProcStudents() {
  try {
    const d = await api('/api/processes');
    const sys = new Set(systemProcs);
    procStuRows = (d.hosts || []).map(h => {
      const all = (h.procs || []).map(p => p.name);
      const user = all.filter(n => !sys.has(n));
      return {
        id: h.id, student: h.name || shortID(h.id), ip: h.ip || '', online: !!h.online,
        procs: all, userProcs: user, count: all.length, userCount: user.length, updated: h.updated
      };
    });
    renderProcStudents();
  } catch {}
}
// 学生机进程概览：点击表头排序（比较器统一为升序语义，方向由 dir 控制；默认在线优先、进程数多在前）
const PROC_STU_SORTERS = {
  student: (a, b) => a.student.localeCompare(b.student, 'zh-Hans-CN'),
  ip: (a, b) => ipCompare(a.ip, b.ip),
  online: (a, b) => (a.online ? 1 : 0) - (b.online ? 1 : 0),
  count: (a, b) => a.count - b.count,
  updated: (a, b) => new Date(a.updated || 0) - new Date(b.updated || 0),
};
const procStuSort = {key: 'online', dir: -1};
function renderProcStudents() {
  const body = $('procStuBody');
  const q = ($('procStuSearch').value || '').trim().toLowerCase();
  const cmp = PROC_STU_SORTERS[procStuSort.key] || PROC_STU_SORTERS.online;
  const rows = procStuRows.filter(s => !q || (s.student + ' ' + s.ip).toLowerCase().includes(q))
    .sort((a, b) =>
      (cmp(a, b) * procStuSort.dir) ||
      ((b.online ? 1 : 0) - (a.online ? 1 : 0)) ||
      a.student.localeCompare(b.student, 'zh-Hans-CN'));
  $('procStuCount').textContent = rows.length + ' 台有上报';
  const pages = Math.max(1, Math.ceil(rows.length / procStuPageSize));
  if (procStuPage > pages) procStuPage = pages;
  if (procStuPage < 1) procStuPage = 1;
  const slice = rows.slice((procStuPage - 1) * procStuPageSize, procStuPage * procStuPageSize);
  if (!slice.length) {
    body.innerHTML = `<tr><td colspan="6" class="empty">${q ? '没有匹配的学生机' : '暂无进程上报'}</td></tr>`;
  } else {
    body.innerHTML = slice.map(s => {
      const list = s.userProcs.length ? s.userProcs.slice(0, 4).map(esc).join('、') + (s.userProcs.length > 4 ? ` 等 ${s.userProcs.length} 个` : '') : '<span class="hint">仅系统进程</span>';
      const hitProc = procSelected && s.procs.includes(procSelected);
      return `<tr data-id="${esc(s.id)}" class="proc-stu-row ${procStuSelected === s.id ? 'sel-row' : ''}" title="点击在下方按进程统计中查看该学生机">
        <td><div class="ellip">${esc(s.student)}</div></td>
        <td class="id-cell">${esc(s.ip || '-')}</td>
        <td><span class="dot ${s.online ? 'on' : 'off'}"></span>${s.online ? '在线' : '离线'}</td>
        <td class="ellip" style="font-family:var(--mono);font-size:12px;">${list}${hitProc ? ' <span class="badge accent" title="运行着当前选中的进程">●</span>' : ''}</td>
        <td>${s.count}</td>
        <td class="cell-sub" style="margin:0;">${timeAgo(s.updated)}</td>
      </tr>`;
    }).join('');
  }
  $('procStuPagerInfo').textContent = rows.length ? `共 ${rows.length} 台 · 第 ${procStuPage}/${pages} 页` : '';
  $('procStuPrev').disabled = procStuPage <= 1;
  $('procStuNext').disabled = procStuPage >= pages;
  body.querySelectorAll('.proc-stu-row').forEach(tr => tr.addEventListener('click', () => {
    procStuSelected = procStuSelected === tr.dataset.id ? '' : tr.dataset.id;
    $('procSearch').value = '';
    procSelected = '';
    renderProcStudents();
    loadProcesses();
  }));
}
bindHeaderSort($('procStuBody').closest('table'), procStuSort,
  () => { procStuPage = 1; renderProcStudents(); }, {online: -1, count: -1, updated: -1});
$('procStuSearch').addEventListener('input', () => {
  clearTimeout(procStuSearchTimer);
  procStuSearchTimer = setTimeout(() => { procStuPage = 1; renderProcStudents(); }, 200);
});
$('procStuPrev').addEventListener('click', () => { procStuPage = Math.max(1, procStuPage - 1); renderProcStudents(); });
$('procStuNext').addEventListener('click', () => { procStuPage++; renderProcStudents(); });
function renderProcSummary() {
  const box = $('procMasterList');
  // 选中了某台学生机时，只显示该机运行的进程
  const stu = procStuSelected ? procStuRows.find(s => s.id === procStuSelected) : null;
  const items = stu ? procSummary.filter(it => stu.procs.includes(it.name)) : procSummary;
  $('procNameCount').textContent = items.length + ' 个进程' + (stu ? `（${esc(stu.student)}）` : '');
  if (!items.length) {
    box.innerHTML = `<div class="master-empty">${stu ? '该学生机暂无进程上报' : (($('procSearch').value || '').trim() ? '没有匹配的进程' : (procHiddenSys ? `当前上报的进程均属于系统进程（已隐藏 ${procHiddenSys} 个），勾选「显示系统进程」可查看` : '暂无进程上报，学生机客户端上线后自动出现'))}</div>`;
    renderProcSysSelect();
    return;
  }
  box.innerHTML = items.map(it => `
    <div class="master-item ${it.name === procSelected ? 'active' : ''}" data-name="${esc(it.name)}" title="${esc(it.name)}">
      <span class="master-name mono">${esc(it.name)}</span>
      <span class="master-meta">${it.system ? '系统 · ' : ''}${it.students} 台${it.instances > it.students ? ' · ' + it.instances + ' 实例' : ''}</span>
    </div>`).join('');
  box.querySelectorAll('.master-item').forEach(el => el.addEventListener('click', () => {
    if (procSelected === el.dataset.name) return;
    procSelected = el.dataset.name;
    procSelStudents.clear();
    renderProcSummary();
    loadProcDetail();
    renderProcStudents();
  }));
  renderProcSysSelect();
}
async function loadProcDetail() {
  if (!procSelected) {
    procDetailRows = [];
    renderProcDetail();
    return;
  }
  try {
    const d = await api('/api/processes?name=' + encodeURIComponent(procSelected));
    const rows = [];
    for (const h of (d.hosts || [])) {
      for (const p of (h.procs || [])) {
        if (p.name !== procSelected) continue;
        rows.push({
          id: h.id, student: h.name || shortID(h.id), ip: h.ip || '', online: !!h.online,
          updated: h.updated, count: p.count, pids: p.pids || []
        });
      }
    }
    rows.sort((a, b) => (b.online - a.online) || a.student.localeCompare(b.student, 'zh-Hans-CN'));
    procDetailRows = rows;
    renderProcDetail();
  } catch {}
}
function renderProcDetail() {
  const head = $('procDetailHead');
  const chips = $('procStuChips');
  const name = procSelected;
  if (!name) {
    head.innerHTML = '<span class="hint">点击左侧进程名，查看运行该进程的学生机</span>';
    chips.innerHTML = '<div class="master-empty">点击左侧进程名查看运行该进程的学生机</div>';
    $('procBulkBar').classList.remove('show');
    procSelStudents.clear();
    return;
  }
  const rows = procDetailRows;
  const total = rows.length;
  const ids = new Set(rows.map(r => r.id));
  for (const id of [...procSelStudents]) if (!ids.has(id)) procSelStudents.delete(id);
  const inBl = blacklist.includes(name);
  const blOff = inBl && blacklistDisabled.has(name);
  const inSys = systemProcs.includes(name);
  const wl = procMode === 'whitelist';
  const op = procMode === 'open';
  const listName = op ? '名单' : procModeListLabel(procMode);
  const blBadge = inBl
    ? (blOff
        ? `<span class="badge" title="该条目已取消勾选：保留在名单里但暂不生效">${op ? '名单' : listName}条目未勾选（暂不生效）</span>`
        : `<span class="badge ${wl ? 'ok' : 'danger'}">${wl ? '已在白名单' : op ? '已在名单' : '已加入黑名单'}</span>`)
    : '';
  head.innerHTML = `<span class="detail-title mono">${esc(name)}</span>
    <span class="badge accent">${total} 台学生机运行</span>
    ${inSys ? '<span class="badge">已排除统计</span>' : ''}
    ${blBadge}
    <span class="sp"></span>
    <button class="btn sm" id="procDetailSys" type="button" title="系统进程默认不参与进程统计；白名单模式下默认放行">${inSys ? '恢复进程统计' : '排除进程统计'}</button>
    ${inBl ? (blOff ? `<button class="btn sm" id="procDetailBlock" type="button" title="勾选启用该条目，立即下发生效">启用${listName}条目</button>` : '') : `<button class="btn sm ${wl || op ? '' : 'danger'}" id="procDetailBlock" type="button" title="${op ? '加入名单（当前开放模式不会执行，切回黑/白名单后生效）' : ''}">加入${listName}</button>`}
    ${total ? `<button class="btn sm" id="procSelAll" type="button" title="勾选全部学生机">全选</button>` : ''}`;
  const blBtn = $('procDetailBlock');
  if (blBtn) blBtn.addEventListener('click', () => updateBlacklist(blOff ? 'enable' : 'add', [name]));
  const sysBtn = $('procDetailSys');
  if (sysBtn) sysBtn.addEventListener('click', () => updateSystemProcs(inSys ? 'remove' : 'add', [name]));
  const allBtn = $('procSelAll');
  if (allBtn) allBtn.addEventListener('click', () => {
    rows.forEach(r => procSelStudents.add(r.id));
    renderProcDetail();
  });
  if (!rows.length) {
    chips.innerHTML = '<div class="master-empty">当前没有学生机运行该进程</div>';
  } else {
    const sorted = sortProcDetailRows(rows);
    chips.innerHTML = sorted.map(r => {
      const on = procSelStudents.has(r.id);
      return `<span class="stu-chip ${on ? 'sel' : ''} ${r.online ? '' : 'off'}" data-id="${esc(r.id)}" title="${esc(r.student)}｜${esc(r.ip || '-')}｜${r.online ? '在线' : '离线'}｜${r.count} 个实例 · PID ${esc(r.pids.join(', '))}">
        <span class="dot ${r.online ? 'on' : 'off'}"></span>${esc(r.student)}</span>`;
    }).join('');
    chips.querySelectorAll('.stu-chip').forEach(ch => ch.addEventListener('click', () => {
      const id = ch.dataset.id;
      procSelStudents.has(id) ? procSelStudents.delete(id) : procSelStudents.add(id);
      syncProcSelection();
    }));
  }
  syncProcSelection();
}
// 进程详情 chips 排序：下拉选择，默认在线优先 + 名称（与原固定顺序一致）
function sortProcDetailRows(rows) {
  const k = ($('procChipSort') && $('procChipSort').value) || 'default';
  const byOnline = (a, b) => (b.online ? 1 : 0) - (a.online ? 1 : 0);
  const byName = (a, b) => a.student.localeCompare(b.student, 'zh-Hans-CN');
  const list = rows.slice();
  if (k === 'name') list.sort(byName);
  else if (k === 'ip') list.sort((a, b) => ipCompare(a.ip, b.ip) || byOnline(a, b));
  else if (k === 'online') list.sort(byOnline);
  else if (k === 'count') list.sort((a, b) => (b.count - a.count) || byName(a, b));
  else list.sort((a, b) => byOnline(a, b) || byName(a, b));
  return list;
}
function syncProcSelection() {
  $('procStuChips').querySelectorAll('.stu-chip').forEach(ch => {
    ch.classList.toggle('sel', procSelStudents.has(ch.dataset.id));
  });
  $('procSelCount').textContent = procSelStudents.size;
  $('procBulkBar').classList.toggle('show', procSelStudents.size > 0);
}
$('procSelClear').addEventListener('click', () => { procSelStudents.clear(); syncProcSelection(); });
$('procChipSort').addEventListener('change', () => renderProcDetail());
$('procSearch').addEventListener('input', () => {
  clearTimeout(procSearchTimer);
  procSearchTimer = setTimeout(() => { loadProcesses(); }, 260);
});
async function killProcesses(targets) {
  if (!targets.length) return toast('请先选择要结束进程的学生机', false);
  const name = procSelected;
  if (!name) return;
  if (!confirm(`确定在 ${targets.length} 台学生机上结束进程「${name}」？`)) return;
  try {
    const d = await api('/api/processes/kill', {method: 'POST', body: JSON.stringify({targets})});
    toast('已下发结束进程「' + name + '」：' + d.targets + ' 台' + (d.skipped ? '，跳过离线 ' + d.skipped + ' 台' : ''), true);
    procSelStudents.clear();
    syncProcSelection();
    loadExecTasks();
  } catch (e) { toast('结束进程失败：' + e.message, false); }
}
$('procKillSel').addEventListener('click', () => {
  if (!procSelected) return toast('请先选择进程', false);
  killProcesses([...procSelStudents].map(id => ({id, names: [procSelected]})));
});

