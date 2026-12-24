/*
 * url-block 管理页脚本 —— ctxmenu.js —— 座位卡右键菜单
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 座位卡右键菜单（参照极域：远程监控 / 开关机 / 管控模式 / 关窗 / 座位） ====================
let ctxMenuEl = null, ctxMenuId = '';
function closeCtxMenu() {
  if (ctxMenuEl) { ctxMenuEl.remove(); ctxMenuEl = null; ctxMenuId = ''; }
}
function ctxItem(label, act, opts = {}) {
  return `<button type="button" class="ctx-item ${opts.danger ? 'danger' : ''} ${opts.on ? 'on' : ''}" data-act="${esc(act)}" ${opts.disabled ? 'disabled style="opacity:.45;cursor:default;"' : ''}>
    ${opts.icon ? `<span class="ci">${opts.icon}</span>` : ''}${esc(label)}${opts.on !== undefined ? '<span class="sw"></span>' : (opts.key ? `<span class="k">${esc(opts.key)}</span>` : '')}
  </button>`;
}
const CTX_ICON = {
  eye: '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/></svg>',
  power: '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M12 3v9"/><path d="M5.6 6.6a8 8 0 1012.8 0"/></svg>',
  lock: '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="10" width="16" height="11" rx="2"/><path d="M8 10V7a4 4 0 018 0v3"/></svg>',
  win: '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="14" rx="2"/><path d="M3 9h18"/></svg>',
  seat: '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="2"/><path d="M9 9h6v6H9z"/></svg>',
};
function openCtxMenu(id, x, y) {
  closeCtxMenu();
  const s = (lastList || []).find(v => v.id === id);
  if (!s) return;
  ctxMenuId = id;
  const name = s.name || shortID(id);
  const modes = [['default', '跟随全局'], ['block_all', '单独封禁'], ['allow_all', '单独放行']];
  const el = document.createElement('div');
  el.className = 'ctx-menu';
  el.innerHTML = `
    <div class="ctx-title"><span class="dot ${s.online ? 'on' : 'off'}"></span>${esc(name)} <span class="hint" style="font-weight:400;">${esc(s.ip || '')}</span></div>
    ${ctxItem('远程监控（大图 + 控制）', 'monitor', {icon: CTX_ICON.eye, disabled: !s.online})}
    <div class="ctx-sep"></div>
    ${ctxItem('远程开机', 'wake', {icon: CTX_ICON.power})}
    ${ctxItem('远程关机', 'shutdown', {icon: CTX_ICON.power, danger: true, disabled: !s.online})}
    ${ctxItem('远程重启', 'reboot', {icon: CTX_ICON.power, disabled: !s.online})}
    <div class="ctx-sep"></div>
    ${modes.map(([m, l]) => ctxItem(l, 'mode:' + m, {icon: CTX_ICON.lock, on: (s.mode || 'default') === m})).join('')}
    <div class="ctx-sep"></div>
    ${ctxItem('关闭所有浏览器窗口', 'close-browsers', {icon: CTX_ICON.win, disabled: !s.online})}
    ${ctxItem('结束指定进程…', 'kill-proc', {icon: CTX_ICON.win, disabled: !s.online})}
    <div class="ctx-sep"></div>
    ${ctxItem('设置座位…', 'seat', {icon: CTX_ICON.seat, key: 'F2'})}
    ${ctxItem('查看学生端属性', 'props')}
  `;
  document.body.appendChild(el);
  ctxMenuEl = el;
  // 定位：避免超出视口
  const rect = el.getBoundingClientRect();
  let px = x, py = y;
  if (px + rect.width > window.innerWidth - 8) px = window.innerWidth - rect.width - 8;
  if (py + rect.height > window.innerHeight - 8) py = window.innerHeight - rect.height - 8;
  el.style.left = px + 'px';
  el.style.top = py + 'px';
  el.addEventListener('click', async e => {
    const btn = e.target.closest('.ctx-item');
    if (!btn || btn.disabled) return;
    const act = btn.dataset.act;
    closeCtxMenu();
    try { await runCtxAction(act, id); } catch (err) { toast('操作失败：' + err.message, false); }
  });
}
async function runCtxAction(act, id) {
  const s = (lastList || []).find(v => v.id === id) || {id};
  const name = s.name || shortID(id);
  if (act === 'monitor') {
    if (!scrOn) await startScreens(true);
    if (!scrOn || !scrIds.includes(id)) return toast('该学生机当前离线，无法查看画面', false);
    openScreenModal(id);
  } else if (act === 'wake') {
    await doWake([id]);
  } else if (act === 'shutdown') {
    await doPowerAction([id], 'shutdown');
  } else if (act === 'reboot') {
    await doPowerAction([id], 'reboot');
  } else if (act.startsWith('mode:')) {
    const mode = act.slice(5);
    await setMode([id], mode);
    await loadStudents();
    toast(`已把「${name}」设为${MODE_LABEL[mode]}`, true);
  } else if (act === 'close-browsers') {
    // 关闭所有浏览器窗口：结束常见浏览器进程（结果记入「执行记录」）
    await api('/api/processes/kill', {method: 'POST', body: JSON.stringify({targets: [{id, names: ['chrome.exe', 'msedge.exe', 'iexplore.exe', 'firefox.exe']}]})});
    toast(`已下发：关闭「${name}」的所有浏览器窗口`, true);
    loadExecTasks();
  } else if (act === 'kill-proc') {
    const v = prompt(`要结束「${name}」上的哪个进程？\n输入进程名（如 chrome.exe），多个用逗号分隔`);
    if (!v) return;
    const names = v.split(/[,，\s]+/).map(x => x.trim()).filter(Boolean);
    if (!names.length) return;
    await api('/api/processes/kill', {method: 'POST', body: JSON.stringify({targets: [{id, names}]})});
    toast(`已下发：在「${name}」上结束 ${names.join('、')}`, true);
    loadExecTasks();
  } else if (act === 'seat') {
    editSeat(id);
  } else if (act === 'props') {
    const mac = s.mac || '无';
    const ver = s.client_version || '-';
    const seen = s.last_seen ? timeAgo(s.last_seen) : '-';
    const seatTxt = s.row ? `${s.row}-${s.col}` : '未排位';
    alert(`学生机属性\n\n机器名：${name}\n机器 ID：${id}\nIP：${s.ip || '-'}\nMAC：${mac}\n座位：${seatTxt}\n分组：${s.group || '未分组'}\n客户端版本：${ver}\n状态：${s.online ? '在线' : '离线'}（最近 ${seen}）\n管控模式：${MODE_LABEL[s.mode] || s.mode || '-'}`);
  }
}
window.addEventListener('click', e => { if (ctxMenuEl && !e.target.closest('.ctx-menu')) closeCtxMenu(); });
window.addEventListener('blur', closeCtxMenu);
window.addEventListener('keydown', e => { if (e.key === 'Escape' && ctxMenuEl) closeCtxMenu(); });
window.addEventListener('resize', closeCtxMenu);
window.addEventListener('scroll', closeCtxMenu, true);
document.addEventListener('keydown', e => {
  if (ctrlOn && scrModalId) {
    if (e.target === $('scrCtrlText')) return; // 文字输入框内的按键不转发
    e.preventDefault();
    const vk = e.keyCode || 0;
    if (vk && !e.repeat) {
      ctrlPressed.add(vk);
      sendInputRaw(scrModalId, [{t: 'keydown', vk}]);
    }
    return;
  }
  if (e.key === 'Escape') closeScreenModal();
});
document.addEventListener('keyup', e => {
  if (ctrlOn && scrModalId) {
    if (e.target === $('scrCtrlText')) return;
    e.preventDefault();
    const vk = e.keyCode || 0;
    if (vk) {
      ctrlPressed.delete(vk);
      sendInputRaw(scrModalId, [{t: 'keyup', vk}]);
    }
  }
});

