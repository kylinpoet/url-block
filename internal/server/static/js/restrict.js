/*
 * url-block 管理页脚本 —— restrict.js —— 机房常用封禁
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 机房常用封禁 ====================
let restrictItems = [], restrictEnabled = new Set(), restrictSig = '';
async function loadRestrictions() {
  if (!authed) return;
  try {
    const d = await api('/api/restrictions');
    restrictItems = d.items || [];
    const list = d.enabled || [];
    const sig = JSON.stringify([restrictItems.map(i => i.key), list]);
    if (sig === restrictSig) return;
    restrictSig = sig;
    restrictEnabled = new Set(list);
    renderRestrictions();
  } catch {}
}
function renderRestrictions() {
  $('navRestrictCount').textContent = restrictEnabled.size;
  $('rstCount').textContent = restrictEnabled.size + ' 项已启用';
  const box = $('restrictList');
  if (!restrictItems.length) {
    box.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">暂无可用的封禁项</div>';
    return;
  }
  box.innerHTML = restrictItems.map(it => {
    const on = restrictEnabled.has(it.key);
    return `<div class="restrict-item ${on ? 'on' : ''}" data-key="${esc(it.key)}">
      <label class="switch" title="${on ? '点击解除' : '点击启用'}">
        <input type="checkbox" class="rst-chk" data-key="${esc(it.key)}" ${on ? 'checked' : ''} />
        <span></span>
      </label>
      <div class="txt">
        <div class="ttl">${esc(it.label)}${it.admin ? ' <span class="badge warn">需管理员</span>' : ''}${on ? ' <span class="badge ok">已启用</span>' : ''}</div>
        <div class="dsc">${esc(it.desc)}</div>
      </div>
    </div>`;
  }).join('');
  box.querySelectorAll('.rst-chk').forEach(chk => chk.addEventListener('change', async () => {
    const next = new Set(restrictEnabled);
    chk.checked ? next.add(chk.dataset.key) : next.delete(chk.dataset.key);
    box.querySelectorAll('.rst-chk').forEach(c => { c.disabled = true; });
    try {
      const d = await api('/api/restrictions', {method: 'POST', body: JSON.stringify({enabled: [...next]})});
      restrictEnabled = new Set(d.enabled || []);
      restrictSig = '';
      renderRestrictions();
      toast(restrictEnabled.size ? '已保存并下发：' + restrictEnabled.size + ' 项策略生效' : '已解除全部封禁策略并下发', true);
    } catch (e) {
      restrictSig = '';
      renderRestrictions();
      toast('保存失败：' + e.message, false);
    }
  }));
  // 整张卡片可点击切换
  box.querySelectorAll('.restrict-item').forEach(item => item.addEventListener('click', e => {
    if (e.target.closest('.switch') || e.target.closest('input')) return;
    const chk = item.querySelector('.rst-chk');
    if (chk && !chk.disabled) chk.click();
  }));
}

