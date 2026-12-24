/*
 * url-block 管理页脚本 —— boot.js —— 启动流程与定时轮询
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 启动与轮询 ====================
checkHealth();
setInterval(checkHealth, 10000);
setInterval(() => { if (authed) loadStudents(); }, 5000);
setInterval(() => { if (authed) loadExecTasks(); }, 5000);
setInterval(() => { if (authed) loadProcesses(); }, 5000);
setInterval(() => { if (authed) loadUrls(); }, 5000);
setInterval(() => { if (authed) loadClientPkg(); }, 15000);
setInterval(() => { if (authed && activeView === 'rules') loadPicker(); }, 10000);
setInterval(() => { if (authed && activeView === 'restrict') loadRestrictions(); }, 10000);
(async () => {
  try {
    if (await checkAuth()) await refreshAll();
    const h = location.hash.replace('#', '');
    if (h === 'grid') showView('students', {grid: true, hash: false});
    else if (h && VIEW_META[h]) showView(h, {hash: false});
    else showView('overview', {hash: false});
  } catch (e) {
    showLogin(e.message || '无法连接服务端');
  }
})();
