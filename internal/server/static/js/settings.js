/*
 * url-block 管理页脚本 —— settings.js —— 系统设置 / 服务端地址 / 客户端安装包
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 设置 ====================
$('saveURL').addEventListener('click', async () => {
  try {
    await api('/api/students/server-url', {method: 'POST', body: JSON.stringify({server_url: $('serverURL').value})});
    toast('服务端地址已下发，学生端将自动跟随', true);
  } catch (e) { toast('下发失败：' + e.message, false); }
});
$('passSave').addEventListener('click', async () => {
  const oldPw = $('passOld').value, newPw = $('passNew').value;
  if (!newPw) return toast('请输入新密码', false);
  try {
    await api('/api/auth/password', {method: 'POST', body: JSON.stringify({old: oldPw, new: newPw})});
    $('passOld').value = ''; $('passNew').value = '';
    toast('管理密码已保存', true);
    setToken('');
    await checkAuth();
  } catch (e) { toast('保存失败：' + e.message, false); }
});

async function loadServerURL() {
  if (!authed) return;
  try { const d = await api('/api/students'); if (d.server_url) $('serverURL').value = d.server_url; } catch {}
}
async function checkHealth() {
  try {
    const r = await fetch('/api/health');
    $('pillHealth').innerHTML = '<span class="dot on"></span>服务正常';
    $('sideDot').className = 'dot on';
    return r.ok;
  } catch {
    $('pillHealth').innerHTML = '<span class="dot off"></span>服务异常';
    $('sideDot').className = 'dot off';
    return false;
  }
}
async function refreshAll() {
  await load();
  await loadStudents();
  await loadServerURL();
  await loadClientPkg();
  await loadExecTasks();
  await loadProcesses();
  await loadUrlIgnore();
  await loadUrls();
  await loadPicker();
  await loadRestrictions();
}

