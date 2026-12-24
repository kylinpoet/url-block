/*
 * url-block 管理页脚本 —— exec.js —— 远程命令执行记录（分页 + 折叠）
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 执行记录（分页 + 折叠） ====================
let execTasks = [];
let execPage = 1, execPageSize = 5, execFilter = '';
let expandedTasks = new Set();
let execTargetPages = {}; // taskID -> target page

function execStateLabel(s) {
  if (s === 'done') return '已完成';
  if (s === 'running') return '执行中';
  if (s === 'unknown') return '无响应';
  return '等待中';
}
function shellLabel(shell) {
  if (shell === 'powershell') return 'PowerShell';
  if (shell === 'power') return '电源操作';
  if (shell === 'process') return '进程管控';
  if (shell === 'url') return '网址窗口';
  return 'cmd';
}
function execCmdText(c) {
  if (c.kind === 'kill_process') return '结束进程：' + String(c.text || '').split(',').join('、');
  if (c.kind === 'close_url') return '关闭窗口：' + (c.text || '');
  return c.text || '';
}
async function loadExecTasks() {
  if (!authed) return;
  try {
    const d = await api('/api/exec/tasks');
    execTasks = d.tasks || [];
    renderExecTasks();
  } catch {}
}
function filteredExecTasks() {
  if (!execFilter) return execTasks;
  return execTasks.filter(t => execFilter === 'done' ? t.state === 'done' : t.state !== 'done');
}
function renderExecTasks() {
  const box = $('execTasks');
  const all = filteredExecTasks();
  const pages = Math.max(1, Math.ceil(all.length / execPageSize));
  if (execPage > pages) execPage = pages;
  if (execPage < 1) execPage = 1;
  const tasks = all.slice((execPage - 1) * execPageSize, execPage * execPageSize);
  $('execTaskCount').textContent = all.length + ' 个任务';
  if (!tasks.length) {
    box.innerHTML = '<div class="empty-state"><b>暂无执行记录</b>下发远程命令、电源操作、结束进程或关闭窗口后，结果会显示在这里</div>';
  } else {
    box.innerHTML = tasks.map(t => {
      let done = 0, total = 0;
      t.targets.forEach(tg => tg.commands.forEach(c => { total++; if (c.state === 'done') done++; }));
      const open = expandedTasks.has(t.id);
      const tPageSize = 10;
      const tPages = Math.max(1, Math.ceil(t.targets.length / tPageSize));
      let tp = execTargetPages[t.id] || 1;
      if (tp > tPages) tp = tPages;
      const targets = t.targets.slice((tp - 1) * tPageSize, tp * tPageSize);
      return `<div class="exec-task ${open ? 'open' : ''}" data-task="${esc(t.id)}">
        <div class="exec-head" data-toggle="${esc(t.id)}">
          <span class="caret"></span>
          <span class="t">${esc(shellLabel(t.shell))}</span>
          <span class="badge ${t.state === 'done' ? 'ok' : 'warn'}">${t.state === 'done' ? '全部完成' : '执行中'}</span>
          <span class="meta">${esc(fmtTime(t.created))}</span>
          <span class="meta">${t.targets.length} 台 · ${done}/${total} 条</span>
          <span class="sp"></span>
          <span class="meta">来源 ${esc(t.by || '-')}</span>
          <span class="badge muted">${open ? '收起' : '展开'}</span>
        </div>
        <div class="exec-body">
          ${targets.map(tg => `
            <div class="exec-target">
              <div class="exec-target-head">
                <b>${esc(tg.name || shortID(tg.client_id))}</b>
                <span class="badge ${tg.state === 'done' ? 'ok' : (tg.state === 'unknown' ? 'muted' : 'warn')}">${execStateLabel(tg.state)}</span>
              </div>
              ${tg.commands.map(c => `
                <div class="exec-cmd">
                  <div class="ct">${esc(execCmdText(c))}</div>
                  <div class="meta">${execStateLabel(c.state)}${c.state === 'done' ? ` · 退出码 ${c.exit_code} · 耗时 ${c.duration_ms} ms` : ''}${c.time ? ' · ' + esc(fmtTime(c.time)) : ''}</div>
                  ${c.error ? `<div class="meta" style="color:var(--danger);">${esc(c.error)}</div>` : ''}
                  ${c.output ? `<pre class="exec-out">${esc(c.output)}</pre>` : ''}
                </div>`).join('')}
            </div>`).join('')}
          ${tPages > 1 ? `<div class="exec-pager">
            <span>共 ${t.targets.length} 台 · 第 ${tp}/${tPages} 页</span>
            <span class="sp"></span>
            <button class="btn xs" data-tpage="prev" data-task="${esc(t.id)}" ${tp <= 1 ? 'disabled' : ''}>上一页</button>
            <button class="btn xs" data-tpage="next" data-task="${esc(t.id)}" ${tp >= tPages ? 'disabled' : ''}>下一页</button>
          </div>` : ''}
        </div>
      </div>`;
    }).join('');
  }
  $('execPagerInfo').textContent = all.length ? `共 ${all.length} 个任务 · 第 ${execPage}/${pages} 页` : '';
  $('execPrev').disabled = execPage <= 1;
  $('execNext').disabled = execPage >= pages;
  let nums = '';
  let start = Math.max(1, execPage - 2), end = Math.min(pages, start + 4);
  start = Math.max(1, end - 4);
  for (let i = start; i <= end; i++) nums += `<button type="button" data-ep="${i}" class="${i === execPage ? 'on' : ''}">${i}</button>`;
  $('execPageNums').innerHTML = nums;
}
$('execTasks').addEventListener('click', e => {
  const tp = e.target.closest('button[data-tpage]');
  if (tp) {
    e.stopPropagation();
    const id = tp.dataset.task;
    const cur = execTargetPages[id] || 1;
    execTargetPages[id] = tp.dataset.tpage === 'next' ? cur + 1 : Math.max(1, cur - 1);
    renderExecTasks();
    return;
  }
  const head = e.target.closest('[data-toggle]');
  if (!head) return;
  const id = head.dataset.toggle;
  if (expandedTasks.has(id)) expandedTasks.delete(id); else expandedTasks.add(id);
  renderExecTasks();
});
$('execFilter').addEventListener('change', () => { execFilter = $('execFilter').value; execPage = 1; renderExecTasks(); });
$('execPageSize').addEventListener('change', () => { execPageSize = parseInt($('execPageSize').value, 10) || 5; execPage = 1; renderExecTasks(); });
$('execPrev').addEventListener('click', () => { execPage = Math.max(1, execPage - 1); renderExecTasks(); });
$('execNext').addEventListener('click', () => { execPage++; renderExecTasks(); });
$('execPageNums').addEventListener('click', e => { const b = e.target.closest('button[data-ep]'); if (b) { execPage = parseInt(b.dataset.ep, 10); renderExecTasks(); } });
$('execRefresh').addEventListener('click', () => loadExecTasks());
$('execFilter').addEventListener('change', () => {});

