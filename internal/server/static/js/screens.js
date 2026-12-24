/*
 * url-block 管理页脚本 —— screens.js —— 屏幕监测 / 远程监控与控制
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 屏幕监测 ====================
let scrOn = false, scrIds = [], scrFrames = {}, scrInterval = 5, scrModalId = '';
let scrStatus = {}; // id -> {input_error, input_window, capture_error, client_elevated}
let scrHeartbeat = null, scrPollTimer = null;

// recordScreenStatus 记录客户端上报的运行状态（输入被拦截 / 抓屏失败 / 权限级别）
function recordScreenStatus(it) {
  if (!it || !it.id) return;
  scrStatus[it.id] = {
    input_error: it.input_error || '',
    input_window: it.input_window || '',
    capture_error: it.capture_error || '',
    client_elevated: typeof it.client_elevated === 'boolean' ? it.client_elevated : undefined,
  };
}

// 机房布局默认自动监测：所有在线学生机都纳入画面订阅（不再需要手动「开始监测」）。
function screenOnlineIds() {
  return (lastList || []).filter(s => s.online).map(s => s.id);
}
async function sendScreenWatch(stop) {
  return api('/api/screen/watch', {method: 'POST', body: JSON.stringify({ids: scrIds, interval: scrInterval, stop: !!stop})});
}
// ensureScreenMonitor 在进入机房布局视图时调用：自动开始监测，并在在线机器变化时同步订阅。
async function ensureScreenMonitor() {
  if (activeView !== 'students' || viewMode !== 'grid') return;
  const ids = screenOnlineIds();
  if (!ids.length) {
    $('scrStatus').textContent = '暂无在线学生机';
    return;
  }
  if (!scrOn) { await startScreens(true); return; }
  const same = ids.length === scrIds.length && ids.every(id => scrIds.includes(id));
  if (same) return;
  scrIds = ids;
  for (const id of Object.keys(scrFrames)) if (!ids.includes(id)) delete scrFrames[id];
  try { await sendScreenWatch(false); } catch {}
  renderLayout(lastList);
}
async function startScreens(silent) {
  const ids = screenOnlineIds();
  if (!ids.length) { $('scrStatus').textContent = '暂无在线学生机'; return; }
  scrInterval = parseInt($('scrInterval').value, 10) || 5;
  scrIds = ids;
  scrOn = true;
  scrFrames = {};
  scrStatus = {};
  $('scrStatus').textContent = `监测中 ${ids.length} 台 · 每 ${scrInterval} 秒刷新`;
  try {
    await sendScreenWatch(false);
  } catch (e) {
    scrOn = false;
    $('scrStatus').textContent = '画面连接失败';
    if (!silent) toast('开始监测失败：' + e.message, false);
    return;
  }
  if (viewMode === 'grid' && activeView === 'students') renderLayout(lastList);
  clearInterval(scrHeartbeat); clearInterval(scrPollTimer);
  scrHeartbeat = setInterval(() => { if (scrOn) sendScreenWatch(false).catch(() => {}); }, 3000);
  scrPollTimer = setInterval(pollScreens, scrInterval * 1000);
  pollScreens();
}
async function stopScreens(silent) {
  if (!scrOn) return;
  scrOn = false;
  clearInterval(scrHeartbeat); clearInterval(scrPollTimer);
  $('scrStatus').textContent = '未开始监测';
  try { await sendScreenWatch(true); } catch {}
  scrStatus = {};
  closeScreenModal();
  scrIds = [];
  scrFrames = {};
  if (viewMode === 'grid' && activeView === 'students') renderLayout(lastList);
  else updateScreenFrames();
  if (!silent) toast('已停止监测', true);
}
async function pollScreens() {
  if (!scrOn || !scrIds.length) return;
  try {
    const d = await api('/api/screens?ids=' + encodeURIComponent(scrIds.join(',')));
    for (const it of (d.items || [])) {
      recordScreenStatus(it);
      if (!it.image) continue;
      const prev = scrFrames[it.id];
      if (prev && prev.seq === it.seq) { prev.updated = it.updated; continue; }
      scrFrames[it.id] = {seq: it.seq, updated: it.updated, size: it.size, url: 'data:image/jpeg;base64,' + it.image};
    }
    updateScreenFrames();
  } catch {}
}
// renderScreenGrid 重绘机房布局（屏幕监测已并入学生机管理：画面直接显示在座位卡里）。
function renderScreenGrid(rebuild) {
  if (viewMode === 'grid' && activeView === 'students') renderLayout(lastList);
  else updateScreenFrames();
}
function updateScreenFrames() {
  let got = 0;
  document.querySelectorAll('.seat[data-id] .seat-thumb').forEach(th => {
    const id = th.querySelector('img')?.dataset.id;
    if (!id) return;
    const f = scrFrames[id];
    const img = th.querySelector('img'), ph = th.querySelector('.ph');
    if (f && f.url) {
      got++;
      if (img.dataset.seq !== String(f.seq)) { img.src = f.url; img.dataset.seq = f.seq; }
      img.style.display = 'block';
      if (ph) ph.style.display = 'none';
    } else {
      img.style.display = 'none';
      if (ph) {
        ph.style.display = '';
        const st = (lastList || []).find(x => x.id === id);
        ph.textContent = st && !st.online ? '离线' : (scrOn ? '等待画面…' : '在线 · 未监测');
      }
    }
  });
  if (scrOn) $('scrStatus').textContent = `监测中 ${scrIds.length} 台 · 已有画面 ${got} 台 · 每 ${scrInterval} 秒刷新`;
  updateScreenModal();
}
function updateScreenModal() {
  if (!scrModalId) return;
  const s = (lastList || []).find(x => x.id === scrModalId) || {id: scrModalId, name: shortID(scrModalId), ip: ''};
  $('scrModalName').textContent = s.name || shortID(scrModalId);
  $('scrModalIp').textContent = s.ip || '-';
  const f = scrFrames[scrModalId];
  const img = $('scrModalImg'), ph = $('scrModalPh'), ts = $('scrModalTs');
  if (f && f.url) {
    if (img.dataset.seq !== String(f.seq)) { img.src = f.url; img.dataset.seq = f.seq; }
    img.style.display = 'block'; ph.style.display = 'none';
    const qLabel = QUALITY_LABEL[scrQuality] || '高清';
    let dims = '';
    if (img.dataset.seq === String(f.seq) && img.complete && img.naturalWidth) {
      dims = `${img.naturalWidth}×${img.naturalHeight} · `;
    }
    ts.textContent = (ctrlOn ? '实时 · ' : timeAgo(f.updated) + ' · ') + qLabel + ' · ' + dims + Math.max(1, Math.round(f.size / 1024)) + ' KB';
  } else {
    img.style.display = 'none'; ph.style.display = '';
    ts.textContent = '等待画面…';
  }
  updateScreenWarn();
}
// updateScreenWarn 根据学生机上报的状态提示"为什么控制没反应"（UIPI / 安全桌面 / 未提权）
function updateScreenWarn() {
  const el = $('scrCtrlWarn');
  if (!el || !scrModalId) return;
  const st = scrStatus[scrModalId] || {};
  let msg = '';
  if (st.capture_error) {
    msg = st.capture_error === 'secure_desktop'
      ? '学生机当前处于锁屏或 UAC 安全桌面：画面无法抓取，远程输入也会失效，请先在学生机上处理。'
      : '学生机画面抓取失败，正在重试…';
  } else if (st.input_error === 'secure_desktop') {
    msg = '远程输入被拦截：学生机当前处于锁屏或 UAC 安全桌面，鼠标键盘无法送入。';
  } else if (st.input_error) {
    const win = st.input_window ? '「' + st.input_window + '」' : '';
    msg = '远程输入被 Windows 拦截：学生机前台窗口' + win + '需要管理员权限（如 regedit、UAC 提示），输入事件被系统丢弃。';
    msg += st.client_elevated === false
      ? ' 学生机客户端当前以普通权限运行，请改为管理员身份运行后再控制管理员窗口。'
      : ' 学生机客户端已是管理员权限，仍失败通常是 UAC 安全桌面拦截（可在机房关闭 UAC）。';
  } else if (ctrlOn && st.client_elevated === false) {
    msg = '提示：学生机客户端未以管理员身份运行，无法远程控制 regedit、UAC 等管理员权限窗口（普通窗口不受影响）。';
  }
  if (msg) { el.textContent = msg; el.style.display = ''; }
  else { el.style.display = 'none'; }
}
function openScreenModal(id) {
  if (scrModalId && scrModalId !== id) setControl(false);
  scrModalId = id;
  $('screenMask').classList.add('show');
  syncFullscreenUI();
  updateScreenModal();
}
function closeScreenModal() {
  if (ctrlOn) setControl(false);
  if (document.fullscreenElement === $('scrModal')) {
    try { document.exitFullscreen(); } catch {}
  }
  $('scrModal').classList.remove('fs');
  syncFullscreenUI();
  scrModalId = '';
  $('screenMask').classList.remove('show');
}

// ---- 全屏观看 / 全屏控制 ----
function modalFullscreenOn() {
  const m = $('scrModal');
  return document.fullscreenElement === m || m.classList.contains('fs');
}
function syncFullscreenUI() {
  $('scrFullBtn').textContent = modalFullscreenOn() ? '退出全屏' : '全屏观看';
}
async function toggleFullscreen() {
  const m = $('scrModal');
  const want = !modalFullscreenOn();
  try {
    if (want) {
      if (m.requestFullscreen) await m.requestFullscreen();
      else m.classList.add('fs');
    } else {
      if (document.fullscreenElement) await document.exitFullscreen();
      else m.classList.remove('fs');
    }
  } catch {
    m.classList.toggle('fs', want); // 浏览器拒绝全屏时的降级：铺满窗口
  }
  syncFullscreenUI();
}
document.addEventListener('fullscreenchange', () => {
  const m = $('scrModal');
  if (document.fullscreenElement !== m) m.classList.remove('fs');
  syncFullscreenUI();
  updateScreenModal();
});

// ---- 远程桌面控制：鼠标 / 键盘事件发送 ----
let ctrlOn = false, ctrlPressed = new Set(), ctrlMovePending = null, ctrlMoveTimer = null, ctrlLastMoveAt = 0, ctrlMouseDown = false;
let realtimeStop = null;
const QUALITY_LABEL = {smooth: '流畅', sd: '标清', hd: '高清', uhd: '超清'};
const QUALITY_RES = {smooth: 640, sd: 960, hd: 1280, uhd: 1920};
let scrQuality = (() => {
  try {
    const q = localStorage.getItem('urlblock_scr_quality');
    return QUALITY_LABEL[q] ? q : 'hd';
  } catch { return 'hd'; }
})();
function updateQualityUI() {
  const q = QUALITY_LABEL[scrQuality] || '高清';
  $('scrQualityBadge').textContent = q + ' ' + (QUALITY_RES[scrQuality] || 1280);
  $('scrQuality').title = '屏幕传输质量：' + q + '（宽 ' + (QUALITY_RES[scrQuality] || 1280) + '，默认高清 1280）';
  if (ctrlOn) $('scrCtrlBadge').textContent = '控制中 · 实时 · ' + q;
}

// controlSession 开启/关闭远程控制实时模式并设置画面质量
function controlSession(id, active, quality) {
  return api('/api/control/session', {method: 'POST', body: JSON.stringify({id, active, quality: quality || scrQuality})});
}
// startRealtimePoll 远程控制期间高频拉取该学生机最新画面（约 10 帧/秒），实现实时画面
function startRealtimePoll() {
  stopRealtimePoll();
  let stopped = false;
  realtimeStop = () => { stopped = true; };
  const tick = async () => {
    if (stopped || !ctrlOn || !scrModalId) return;
    const id = scrModalId;
    try {
      const d = await api('/api/screens?ids=' + encodeURIComponent(id));
      for (const it of (d.items || [])) {
        recordScreenStatus(it);
        if (!it.image) continue;
        const prev = scrFrames[it.id];
        if (!prev || prev.seq !== it.seq) {
          scrFrames[it.id] = {seq: it.seq, updated: it.updated, size: it.size, url: 'data:image/jpeg;base64,' + it.image};
        } else if (it.updated) {
          prev.updated = it.updated;
        }
      }
      updateScreenFrames();
    } catch (e) {}
    if (!stopped && ctrlOn) setTimeout(tick, 90);
  };
  tick();
}
function stopRealtimePoll() {
  if (realtimeStop) { realtimeStop(); realtimeStop = null; }
}

function sendInputRaw(id, events) {
  if (!id || !events || !events.length) return;
  const headers = {'Content-Type': 'application/json'};
  const t = getToken();
  if (t) headers['X-Auth-Token'] = t;
  fetch('/api/control/input', {method: 'POST', headers, body: JSON.stringify({id, events})})
    .then(r => {
      if (r.status === 401) { setToken(''); showLogin('登录已失效，请重新输入密码'); }
      else if (r.status === 409 && ctrlOn) { toast('该学生机已停止监测，远程控制已退出', false); setControl(false); }
    })
    .catch(() => {});
}
function releaseCtrlKeys() {
  if (!scrModalId || !ctrlPressed.size) return;
  const evs = [...ctrlPressed].map(vk => ({t: 'keyup', vk}));
  ctrlPressed.clear();
  sendInputRaw(scrModalId, evs);
}
async function setControl(on) {
  if (on && !scrOn) return toast('请先开始屏幕监测', false);
  if (on === ctrlOn) return;
  const id = scrModalId;
  if (!id) return;
  if (on) {
    try {
      await controlSession(id, true, scrQuality);
    } catch (e) {
      toast('开启远程控制失败：' + e.message, false);
      return;
    }
    if (scrModalId !== id) return; // 请求期间弹窗已关闭
  }
  if (!on) {
    releaseCtrlKeys();
    if (ctrlMoveTimer) { clearTimeout(ctrlMoveTimer); ctrlMoveTimer = null; }
    ctrlMovePending = null;
    ctrlMouseDown = false;
    stopRealtimePoll();
    controlSession(id, false).catch(() => {});
  }
  ctrlOn = on;
  $('scrCtrlBtn').style.display = on ? 'none' : '';
  $('scrCtrlBar').style.display = on ? 'flex' : 'none';
  $('scrCtrlBadge').style.display = on ? '' : 'none';
  $('scrCtrlBadge').textContent = '控制中 · 实时 · ' + (QUALITY_LABEL[scrQuality] || '高清');
  $('scrBig').classList.toggle('controlling', on);
  document.body.classList.toggle('scr-controlling', on);
  if (on) {
    startRealtimePoll();
    toast('远程控制已开启：画面实时传输（' + (QUALITY_LABEL[scrQuality] || '高清') + '），点击画面操作鼠标，键盘直接输入到学生机', true);
  }
  updateScreenModal();
}
// imgNormCoords 把鼠标位置换算为相对画面内容的 0..1 坐标（考虑 object-fit: contain 留白）
function imgNormCoords(e) {
  const img = $('scrModalImg');
  const rect = img.getBoundingClientRect();
  const nw = img.naturalWidth || 16, nh = img.naturalHeight || 9;
  const scale = Math.min(rect.width / nw, rect.height / nh);
  const dw = nw * scale, dh = nh * scale;
  const ox = rect.left + (rect.width - dw) / 2;
  const oy = rect.top + (rect.height - dh) / 2;
  let x = (e.clientX - ox) / dw, y = (e.clientY - oy) / dh;
  x = Math.min(1, Math.max(0, x));
  y = Math.min(1, Math.max(0, y));
  return {x: Math.round(x * 10000) / 10000, y: Math.round(y * 10000) / 10000};
}
// queueMouseMove 节流发送鼠标移动（约 25 次/秒）
function queueMouseMove(x, y) {
  ctrlMovePending = {t: 'move', x, y};
  const now = performance.now();
  const wait = Math.max(0, 35 - (now - ctrlLastMoveAt));
  if (wait <= 0) {
    ctrlLastMoveAt = now;
    sendInputRaw(scrModalId, [ctrlMovePending]);
    ctrlMovePending = null;
    return;
  }
  if (ctrlMoveTimer) return;
  ctrlMoveTimer = setTimeout(() => {
    ctrlMoveTimer = null;
    if (ctrlOn && ctrlMovePending) {
      ctrlLastMoveAt = performance.now();
      sendInputRaw(scrModalId, [ctrlMovePending]);
      ctrlMovePending = null;
    }
  }, wait);
}
function mouseButtonName(btn) { return btn === 2 ? 'right' : (btn === 1 ? 'middle' : 'left'); }
const scrBig = $('scrBig');
scrBig.addEventListener('mousemove', e => {
  if (!ctrlOn) return;
  const p = imgNormCoords(e);
  queueMouseMove(p.x, p.y);
});
scrBig.addEventListener('mousedown', e => {
  if (!ctrlOn) return;
  e.preventDefault();
  ctrlMouseDown = true;
  const p = imgNormCoords(e);
  sendInputRaw(scrModalId, [{t: 'down', x: p.x, y: p.y, b: mouseButtonName(e.button)}]);
});
window.addEventListener('mouseup', e => {
  if (!ctrlOn || !ctrlMouseDown) return;
  ctrlMouseDown = false;
  const p = imgNormCoords(e);
  sendInputRaw(scrModalId, [{t: 'up', x: p.x, y: p.y, b: mouseButtonName(e.button)}]);
});
scrBig.addEventListener('wheel', e => {
  if (!ctrlOn) return;
  e.preventDefault();
  sendInputRaw(scrModalId, [{t: 'wheel', d: e.deltaY > 0 ? -1 : 1}]);
}, {passive: false});
scrBig.addEventListener('contextmenu', e => { if (ctrlOn) e.preventDefault(); });
function sendCtrlText() {
  const inp = $('scrCtrlText');
  const text = inp.value;
  if (!text) return;
  sendInputRaw(scrModalId, [{t: 'text', text}]);
  inp.value = '';
}
$('scrCtrlSendText').addEventListener('click', sendCtrlText);
$('scrCtrlText').addEventListener('keydown', e => {
  if (e.key === 'Enter') { e.preventDefault(); sendCtrlText(); }
});
window.addEventListener('blur', () => { if (ctrlOn) releaseCtrlKeys(); });

$('scrModalClose').addEventListener('click', closeScreenModal);
$('screenMask').addEventListener('click', e => { if (e.target === $('screenMask') && !ctrlOn) closeScreenModal(); });
$('scrCtrlBtn').addEventListener('click', () => setControl(true));
$('scrCtrlStop').addEventListener('click', async () => { await setControl(false); toast('已停止远程控制', true); });
$('scrFullBtn').addEventListener('click', toggleFullscreen);
$('scrModalImg').addEventListener('load', () => updateScreenModal());
// 画质切换：控制中立即生效（服务端通知客户端切换抓屏参数），并在控制条/时间栏显示当前档位与分辨率
$('scrQuality').value = scrQuality;
updateQualityUI();
$('scrQuality').addEventListener('change', async () => {
  scrQuality = $('scrQuality').value;
  try { localStorage.setItem('urlblock_scr_quality', scrQuality); } catch {}
  updateQualityUI();
  updateScreenModal();
  if (ctrlOn && scrModalId) {
    try {
      await controlSession(scrModalId, true, scrQuality);
      toast('画面质量已切换为「' + QUALITY_LABEL[scrQuality] + '（' + QUALITY_RES[scrQuality] + ' 宽）」', true);
    } catch (e) {
      toast('切换画质失败：' + e.message, false);
    }
  }
});
$('scrInterval').addEventListener('change', async () => {
  if (!scrOn) return;
  scrInterval = parseInt($('scrInterval').value, 10) || 5;
  try { await sendScreenWatch(false); } catch {}
  clearInterval(scrPollTimer);
  scrPollTimer = setInterval(pollScreens, scrInterval * 1000);
});
$('scrSort').addEventListener('change', () => { if (viewMode === 'grid') renderLayout(lastList); });

