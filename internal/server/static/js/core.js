/*
 * url-block 管理页脚本 —— core.js
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
'use strict';
const $ = id => document.getElementById(id);
const TOKEN_KEY = 'urlblock_admin_token';
let authed = false;
let serverVersion = 0;
let serverInfo = { server_version: '', client_version: '', client_available: false, client_pkg: null };
let activeView = 'overview';

function toast(msg, ok) {
  const t = $('toast');
  t.textContent = msg;
  t.className = 'toast show ' + (ok ? 'ok' : 'err');
  clearTimeout(toast._timer);
  toast._timer = setTimeout(() => { t.className = 'toast'; }, 2400);
}
function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'}[c]));
}
function fmtTime(iso) {
  if (!iso) return '-';
  const d = new Date(iso);
  if (isNaN(d.getTime()) || d.getTime() < 946684800000) return '-';
  const p = n => String(n).padStart(2, '0');
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}
function timeAgo(iso) {
  if (!iso) return '-';
  const t = new Date(iso).getTime();
  if (!t || isNaN(t) || t < 946684800000) return '-';
  const sec = Math.floor((Date.now() - t) / 1000);
  if (sec < 60) return sec + ' 秒前';
  if (sec < 3600) return Math.floor(sec / 60) + ' 分钟前';
  if (sec < 86400) return Math.floor(sec / 3600) + ' 小时前';
  return Math.floor(sec / 86400) + ' 天前';
}
function shortID(id) { return id.length > 10 ? id.slice(0, 8) + '…' : id; }
function fmtSize(n) {
  if (!n) return '0 B';
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  return (n / 1024 / 1024).toFixed(2) + ' MB';
}
function versionNewer(latest, cur) {
  if (!cur) return true;
  if (!latest || latest === 'dev') return false;
  if (cur === latest) return false;
  if (cur === 'dev') return true;
  const a = String(latest).split(/[^0-9]+/).filter(Boolean).map(Number);
  const b = String(cur).split(/[^0-9]+/).filter(Boolean).map(Number);
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    const x = a[i] || 0, y = b[i] || 0;
    if (x !== y) return x > y;
  }
  return false;
}

// ---- 会话与 API ----
function getToken() { return localStorage.getItem(TOKEN_KEY) || ''; }
function setToken(t) { t ? localStorage.setItem(TOKEN_KEY, t) : localStorage.removeItem(TOKEN_KEY); }
function showLogin(msg) {
  authed = false;
  $('loginErr').textContent = msg || '';
  $('loginMask').classList.add('show');
  $('loginPass').focus();
  $('loginPass').select();
  $('btnLogout').style.display = 'none';
}
function hideLogin() {
  $('loginMask').classList.remove('show');
  $('loginErr').textContent = '';
  $('btnLogout').style.display = '';
}
async function api(path, opts = {}) {
  const headers = Object.assign({'Content-Type': 'application/json'}, opts.headers || {});
  const t = getToken();
  if (t) headers['X-Auth-Token'] = t;
  const r = await fetch(path, Object.assign({}, opts, {headers}));
  let d = null;
  try { d = await r.json(); } catch {}
  if (r.status === 401) {
    setToken('');
    showLogin('登录已失效，请重新输入密码');
    throw new Error(d && d.error ? d.error : '请先登录');
  }
  if (!r.ok) throw new Error(d && d.error ? d.error : 'HTTP ' + r.status);
  return d || {};
}
async function checkAuth() {
  const d = await api('/api/auth/status');
  const st = $('passState');
  st.textContent = d.enabled ? '已启用' : '未设置';
  st.className = 'badge ' + (d.enabled ? 'ok' : 'warn');
  if (d.enabled && !d.authed) { showLogin(); return false; }
  authed = true;
  hideLogin();
  return true;
}
$('loginForm').addEventListener('submit', async e => {
  e.preventDefault();
  $('loginErr').textContent = '';
  try {
    const d = await api('/api/auth/login', {method: 'POST', body: JSON.stringify({password: $('loginPass').value})});
    setToken(d.token);
    authed = true;
    $('loginPass').value = '';
    hideLogin();
    toast('登录成功', true);
    await refreshAll();
  } catch (err) {
    $('loginErr').textContent = err.message || '密码错误';
  }
});
$('btnLogout').addEventListener('click', async () => {
  try { await api('/api/auth/logout', {method: 'POST'}); } catch {}
  setToken('');
  showLogin('已退出登录');
});

// ---- 视图切换 ----
const VIEW_META = {
  overview: ['概览', '机房上网与终端管控总览'],
  rules: ['网址黑名单', '维护网址黑名单 / 白名单（两份独立名单，域名、路径、关键字），支持从学生机访问记录中批量选取'],
  students: ['学生机管理', '机房布局、实时屏幕监测、右键远程操作、分组与远程电源'],
  process: ['进程黑名单', '按进程名/关键字筛选学生机，批量结束进程或加入名单自动管控（黑名单/白名单）'],
  urls: ['网页访问监控', '实时查看学生机上打开的网页（按根域名统计），可设置监控白名单（默认不显示、不关闭的网址）、批量关闭窗口或加入网址名单'],
  commands: ['远程命令', '向勾选的学生机批量下发 cmd / PowerShell 命令'],
  exec: ['执行记录', '远程命令、电源操作、进程管控与关窗任务的结果（分页查看）'],
  restrict: ['机房封禁', '一键禁用任务管理器、注册表、控制面板、防火墙等常用管控项'],
  settings: ['系统设置', '服务端地址、管理密码与客户端自动升级'],
};
function showView(name, opts = {}) {
  if (name === 'grid' || name === 'screens') { name = 'students'; opts.grid = true; } // 屏幕监测已并入学生机管理的机房布局视图
  if (!VIEW_META[name]) name = 'overview';
  if (activeView === 'students' && name !== 'students' && scrOn) stopScreens(true);
  activeView = name;
  document.querySelectorAll('.view').forEach(v => v.classList.toggle('active', v.id === 'view-' + name));
  document.querySelectorAll('#nav .nav-item').forEach(b => b.classList.toggle('active', b.dataset.view === name));
  $('pageTitle').textContent = VIEW_META[name][0];
  $('pageSub').textContent = VIEW_META[name][1];
  if (name === 'rules' && ruleMode === 'whitelist') $('pageTitle').textContent = '网址白名单';
  if (name === 'rules' && ruleMode === 'open') $('pageTitle').textContent = '网址开放模式';
  if (name === 'process' && procMode === 'whitelist') $('pageTitle').textContent = '进程白名单';
  if (name === 'process' && procMode === 'open') $('pageTitle').textContent = '进程开放模式';
  if (name === 'students') {
    setView(opts.grid ? 'grid' : viewMode);
  }
  if (opts.hash !== false) {
    const h = name === 'students' && viewMode === 'grid' ? '#grid' : '#' + name;
    if (location.hash !== h) history.replaceState(null, '', h);
  }
  if (name === 'exec') loadExecTasks();
  if (name === 'process') loadProcesses();
  if (name === 'urls') { loadUrlIgnore(); loadUrls(); }
  if (name === 'rules') loadPicker();
  if (name === 'restrict') loadRestrictions();
  refreshPolicyStrips();
}
document.querySelectorAll('#nav .nav-item').forEach(b => b.addEventListener('click', () => showView(b.dataset.view)));
document.querySelectorAll('[data-goto]').forEach(b => b.addEventListener('click', () => showView(b.dataset.goto)));
window.addEventListener('hashchange', () => {
  const h = location.hash.replace('#', '') || 'overview';
  if (h === 'grid') showView('students', {grid: true, hash: false});
  else showView(h, {hash: false});
});

