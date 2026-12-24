/*
 * url-block 管理页脚本 —— commands.js —— 批量命令执行
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 远程命令 ====================
$('execSend').addEventListener('click', async () => {
  const ids = [...selected];
  if (!ids.length) return toast('请先在「学生机管理」勾选目标机器', false);
  const cmds = $('execCmds').value;
  if (!cmds.trim()) return toast('请输入要执行的命令', false);
  if (!confirm(`确定在 ${ids.length} 台学生机上执行这些命令？`)) return;
  $('execSend').disabled = true;
  try {
    const d = await api('/api/exec/dispatch', {method: 'POST', body: JSON.stringify({ids, shell: $('execShell').value, commands: cmds})});
    toast('已下发 ' + d.commands + ' 条命令到 ' + d.targets + ' 台机器', true);
    await loadExecTasks();
  } catch (e) { toast('下发失败：' + e.message, false); }
  finally { $('execSend').disabled = false; }
});
$('execClear').addEventListener('click', async () => {
  if (!confirm('清空全部执行记录？')) return;
  try { await api('/api/exec/clear', {method: 'POST'}); await loadExecTasks(); toast('已清空执行记录', true); }
  catch (e) { toast('清空失败：' + e.message, false); }
});
$('execClear2').addEventListener('click', () => $('execClear').click());

