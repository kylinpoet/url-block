/*
 * url-block 管理页脚本 —— policy.js —— 概览页网址 / 进程策略卡
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 策略条（网址 / 进程管控策略一览与切换） ====================
// 策略条集中展示当前「网址策略」与「进程策略」，并提供开放 / 黑名单 / 白名单三态切换。
// 网址策略修改写入本地草稿（需到「网址名单」页保存下发）；进程策略修改立即下发。
// 与截图中「全部开放 / 白名单 / 黑名单」按钮的作用一致，便于教师在一处总览与切换。
const POLICY_ICON = {
  globe: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.5 2.6 3.8 5.7 3.8 9S14.5 18.4 12 21c-2.5-2.6-3.8-5.7-3.8-9S9.5 5.6 12 3z"/></svg>',
  chip: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="M9 9h6v6H9z"/><path d="M9 2v2M15 2v2M9 20v2M15 20v2M2 9h2M2 15h2M20 9h2M20 15h2"/></svg>',
};
const POLICY_MODE_TEXT = {
  open: ['开放模式', '全部放行，不拦截任何网址', '全部放行，不结束任何进程'],
  blacklist: ['黑名单模式', '拦截名单内网址，其余正常访问', '结束名单内进程，其余正常运行'],
  whitelist: ['白名单模式', '仅允许名单内网址，其余全部拦截', '仅允许名单内进程，其余自动结束'],
};
function policyModeLabel(kind, m) {
  const idx = kind === 'proc' ? 2 : 1;
  return POLICY_MODE_TEXT[m] ? POLICY_MODE_TEXT[m][idx] : '';
}
function policyModeName(m) { return POLICY_MODE_TEXT[m] ? POLICY_MODE_TEXT[m][0] : '黑名单模式'; }
// renderPolicyStrip 渲染策略条；传入容器 id 以便在不同页面复用。
function renderPolicyStrip(el) {
  if (!el) return;
  const urlMode = ruleMode || 'blacklist';
  const pm = procMode || 'blacklist';
  const urlList = ruleDraft[urlMode] || ruleDraft.blacklist;
  const urlN = enabledCount(urlList);
  const urlOff = urlList.items.length - urlN;
  const procN = blacklist.filter(n => !blacklistDisabled.has(n)).length;
  const procOff = blacklist.length - procN;
  const iconCls = m => m === 'open' ? 'open' : (m === 'whitelist' ? 'white' : 'black');
  el.innerHTML = `
    <div class="policy-card">
      <div class="ico ${iconCls(urlMode)}">${POLICY_ICON.globe}</div>
      <div class="txt">
        <div class="ttl">网址策略 <span class="badge ${urlMode === 'open' ? 'ok' : (urlMode === 'whitelist' ? '' : 'danger')}">${policyModeName(urlMode)}</span></div>
        <div class="dsc">${policyModeLabel('url', urlMode)}${urlMode === 'open' ? '' : ` · 已启用 ${urlN} 条`}${urlOff ? `（${urlOff} 条未勾选）` : ''}</div>
      </div>
      <div class="seg" data-policy="url">
        <button type="button" data-mode="open" class="${urlMode === 'open' ? 'on' : ''}" title="全部放行：不拦截任何网址（名单保留，切回后恢复生效）">全部开放</button>
        <button type="button" data-mode="blacklist" class="${urlMode === 'blacklist' ? 'on' : ''}" title="拦截黑名单内已启用（勾选）的网址，其余正常访问">黑名单</button>
        <button type="button" data-mode="whitelist" class="${urlMode === 'whitelist' ? 'on' : ''}" title="仅允许白名单内已启用（勾选）的网址，其余全部拦截">白名单</button>
      </div>
    </div>
    <div class="policy-card">
      <div class="ico ${iconCls(pm)}">${POLICY_ICON.chip}</div>
      <div class="txt">
        <div class="ttl">进程策略 <span class="badge ${pm === 'open' ? 'ok' : (pm === 'whitelist' ? '' : 'danger')}">${policyModeName(pm)}</span></div>
        <div class="dsc">${policyModeLabel('proc', pm)}${pm === 'open' ? '' : ` · 已启用 ${procN} 个`}${procOff ? `（${procOff} 个未勾选）` : ''}</div>
      </div>
      <div class="seg" data-policy="proc">
        <button type="button" data-mode="open" class="${pm === 'open' ? 'on' : ''}" title="全部放行：不结束任何进程（名单保留）">全部开放</button>
        <button type="button" data-mode="blacklist" class="${pm === 'blacklist' ? 'on' : ''}" title="结束黑名单内进程，其余正常运行">黑名单</button>
        <button type="button" data-mode="whitelist" class="${pm === 'whitelist' ? 'on' : ''}" title="仅允许白名单内进程，其余自动结束">白名单</button>
      </div>
    </div>`;
  el.querySelectorAll('.seg[data-policy]').forEach(seg => seg.addEventListener('click', async e => {
    const btn = e.target.closest('button[data-mode]');
    if (!btn) return;
    const mode = btn.dataset.mode;
    if (seg.dataset.policy === 'url') {
      if (mode === ruleMode) return;
      if (mode === 'whitelist' && !confirm('切换为白名单模式：仅白名单内已启用的网址可访问，其余全部拦截。\n（只修改草稿，需到「网址名单」页点「保存并下发」生效）')) return;
      setRuleModeUI(mode);
      updateRuleDirtyUI();
      refreshPolicyStrips();
      toast('网址策略已切为「' + policyModeName(mode) + '」（未保存），请到「网址名单」页点「保存并下发」生效', true);
    } else {
      if (mode === procMode) return;
      if (mode === 'whitelist' && !confirm('切换为白名单模式：仅名单内进程允许运行，其余进程将被结束。\n确定切换并立即下发？')) return;
      if (mode === 'open' && !confirm('切换为开放模式：学生机上不再结束任何进程（名单保留，切回后恢复）。\n确定切换并立即下发？')) return;
      try {
        await switchProcMode(mode);
        refreshPolicyStrips();
      } catch (err) { toast('切换进程策略失败：' + err.message, false); }
    }
  }));
}
// refreshPolicyStrips 刷新概览页的策略条（策略条只在概览页显示，各名单页用自身的分段开关编辑）。
function refreshPolicyStrips() {
  renderPolicyStrip($('policyStripOverview'));
}

