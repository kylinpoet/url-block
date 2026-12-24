/*
 * url-block 管理页脚本 —— rules.js —— 网址黑名单 / 白名单 / 开放模式（两份独立名单，规则以勾选方式启用）
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 网址名单（黑名单 / 白名单：两份独立名单，规则以勾选方式启用） ====================
// ruleDraft / ruleSaved 的每一份名单形如 { items: [pattern...], disabled: Set<pattern> }：
//   items    名单里的全部规则（保持录入顺序）
//   disabled 被取消勾选（停用）的规则：仍留在名单里，但不生效、不下发
// 新加入的规则默认勾选（启用）；保存时把 items 与 disabled 一起提交给服务端。
let ruleMode = 'blacklist'; // 当前编辑/生效的名单模式
let ruleDraft = { blacklist: {items: [], disabled: new Set()}, whitelist: {items: [], disabled: new Set()} }; // 本地草稿（保存前不下发）
let ruleSaved = { mode: 'blacklist', blacklist: {items: [], disabled: new Set()}, whitelist: {items: [], disabled: new Set()} }; // 最近一次从服务端加载/保存的状态
function ruleModeLabel(m) { return m === 'whitelist' ? '白名单模式' : m === 'open' ? '开放模式' : '黑名单模式'; }
function ruleListLabel(m) { return m === 'whitelist' ? '白名单' : '黑名单'; }
function splitRuleLines(text) { return String(text || '').split(/\r?\n/).map(x => x.trim()).filter(Boolean); }
function newRuleList(items, disabled) {
  return { items: (items || []).map(x => String(x).trim()).filter(Boolean), disabled: new Set(disabled || []) };
}
// ruleText 把名单草稿拼成换行文本（供策略条等只需要"规则条数"的地方复用）
function ruleText(list) { return list.items.join('\n'); }
// enabledCount 当前名单里已勾选（生效）的规则条数
function enabledCount(list) { return list.items.filter(x => !list.disabled.has(x)).length; }
function ruleIsDirty() {
  const same = k => JSON.stringify(ruleDraft[k].items) === JSON.stringify(ruleSaved[k].items) &&
    [...ruleDraft[k].disabled].sort().join('\n') === [...ruleSaved[k].disabled].sort().join('\n');
  return ruleMode !== ruleSaved.mode || !same('blacklist') || !same('whitelist');
}
// 规则类型徽标：通配 / 路径 / 关键字 / 域名
function ruleKindBadge(p) {
  if (/^kw:/i.test(p)) return '<span class="badge muted rule-kind">关键字</span>';
  if (p.startsWith('*.')) return '<span class="badge accent rule-kind">通配</span>';
  if (p.includes('/')) return '<span class="badge rule-kind">路径</span>';
  return '<span class="badge ok rule-kind">域名</span>';
}
// ruleSearchQuery 返回当前规则列表搜索框的模糊搜索词（小写，去首尾空白）
function ruleSearchQuery() {
  const el = $('ruleListSearch');
  return el ? String(el.value || '').trim().toLowerCase() : '';
}
// ruleVisibleItems 返回当前名单里匹配搜索词的条目（含在 items 中的原始下标）：
// 模糊搜索 = 不区分大小写的包含匹配；未输入搜索词时返回全部条目。
function ruleVisibleItems(list) {
  const q = ruleSearchQuery();
  const out = [];
  list.items.forEach((p, i) => { if (!q || p.toLowerCase().includes(q)) out.push({p, i}); });
  return out;
}
function renderRuleList() {
  const box = $('ruleList');
  if (!box) return;
  const op = ruleMode === 'open';
  const list = ruleDraft[op ? 'blacklist' : ruleMode];
  const selAll = $('ruleSelAll');
  const q = ruleSearchQuery();
  if (op) {
    box.innerHTML = '<div class="empty-state"><b>当前为开放模式：全部放行</b>不拦截任何网址；两份名单已保留，切回黑名单 / 白名单模式后可继续编辑。</div>';
    $('ruleListInfo').textContent = '';
    if (selAll) { selAll.checked = false; selAll.indeterminate = false; selAll.disabled = true; }
    return;
  }
  const visible = ruleVisibleItems(list);
  const on = list.items.filter(x => !list.disabled.has(x)).length;
  $('ruleListInfo').textContent = list.items.length
    ? `已启用 ${on} / ${list.items.length} 条` + (list.disabled.size ? `（${list.disabled.size} 条未勾选）` : '') +
      (q ? ` · 匹配 ${visible.length} 条` : '')
    : '';
  if (selAll) {
    const visOn = visible.filter(x => !list.disabled.has(x.p)).length;
    selAll.disabled = visible.length === 0;
    selAll.checked = visible.length > 0 && visOn === visible.length;
    selAll.indeterminate = visOn > 0 && visOn < visible.length;
  }
  if (!list.items.length) {
    box.innerHTML = `<div class="empty-state"><b>${ruleMode === 'whitelist' ? '白名单为空' : '黑名单为空'}</b>${ruleMode === 'whitelist' ? '白名单为空时会拦截所有网址' : '在上方输入框输入网址后回车，或从右侧访问记录中选取'}</div>`;
    return;
  }
  if (!visible.length) {
    box.innerHTML = `<div class="empty-state"><b>没有匹配「${esc(q)}」的规则</b>换一个关键词试试，或清空搜索框查看全部规则</div>`;
    return;
  }
  box.innerHTML = visible.map(({p, i}) => {
    const off = list.disabled.has(p);
    return `<div class="rule-row${off ? ' off' : ''}" data-i="${i}">
      <input type="checkbox" class="chk rule-chk" data-i="${i}" ${off ? '' : 'checked'} title="${off ? '未启用：不会拦截/放行' : '已启用'}" />
      ${ruleKindBadge(p)}
      <span class="rule-pat" title="${esc(p)}">${esc(p)}</span>
      <div class="ops"><button class="btn xs danger rule-del" data-i="${i}" type="button" title="从名单中删除">删除</button></div>
    </div>`;
  }).join('');
  box.querySelectorAll('.rule-chk').forEach(c => c.addEventListener('change', () => {
    const p = list.items[+c.dataset.i];
    if (!p) return;
    c.checked ? list.disabled.delete(p) : list.disabled.add(p);
    renderRuleList();
    updateRuleDirtyUI();
  }));
  box.querySelectorAll('.rule-del').forEach(b => b.addEventListener('click', () => {
    const i = +b.dataset.i;
    const p = list.items[i];
    if (!p) return;
    if (!confirm('从' + ruleListLabel(ruleMode) + '中删除规则：' + p + '？')) return;
    list.items.splice(i, 1);
    list.disabled.delete(p);
    renderRuleList();
    updateRuleDirtyUI();
  }));
}
function updateRuleDirtyUI() {
  $('dirty').style.display = ruleIsDirty() ? 'inline' : 'none';
  const op = ruleMode === 'open';
  const list = ruleDraft[op ? 'blacklist' : ruleMode];
  const total = list.items.length, on = enabledCount(list);
  $('count').textContent = op ? '全部放行' : `${on} / ${total} 条启用`;
  $('navRuleCount').textContent = op ? '开放' : on;
  $('ovRules').textContent = op ? '全部放行' : on;
  $('ovRulesFoot').textContent = '规则版本 v' + serverVersion + ' · ' + ruleModeLabel(ruleMode) +
    (op ? '' : (total !== on ? ` · ${total - on} 条未勾选` : ''));
}
function setRuleModeUI(m) {
  const nextMode = (m === 'whitelist' || m === 'open') ? m : 'blacklist';
  // 切换名单（黑/白/开放）时清空搜索词，避免上一份名单的筛选条件把新名单整页滤空
  if (nextMode !== ruleMode && $('ruleListSearch')) $('ruleListSearch').value = '';
  ruleMode = nextMode;
  const wl = ruleMode === 'whitelist';
  const op = ruleMode === 'open';
  document.querySelectorAll('#ruleModeSeg button').forEach(b => b.classList.toggle('on', b.dataset.mode === ruleMode));
  $('ruleModeHint').textContent = op ? '全部放行：不拦截任何网址（两份名单保留，切回后恢复生效）'
    : wl ? '仅允许访问白名单内已启用的网址，其余全部拦截' : '拦截黑名单内已启用的网址，其余正常访问';
  $('ruleTitle').textContent = op ? '网址开放模式' : wl ? '网址白名单' : '网址黑名单';
  $('navRuleLabel').textContent = op ? '网址开放模式' : wl ? '网址白名单' : '网址黑名单';
  $('ovRuleLabel').textContent = op ? '网址开放模式' : wl ? '网址白名单' : '网址黑名单';
  $('ruleAddInput').placeholder = op
    ? '开放模式下不使用名单'
    : wl ? '输入允许访问的网址后回车添加，如 bilibili.com、*.school.edu.cn、kw:学习'
         : '输入要拦截的网址后回车添加，如 a.com、*.b.com、kw:bilibili';
  $('ruleAddInput').disabled = op;
  $('ruleAddBtn').disabled = op;
  $('ruleKwAdd').disabled = op;
  if (activeView === 'rules') $('pageTitle').textContent = op ? '网址开放模式' : wl ? '网址白名单' : '网址黑名单';
  renderRuleList();
  updatePickerUI();
  updateRuleDirtyUI();
  refreshPolicyStrips();
}
document.querySelectorAll('#ruleModeSeg button').forEach(b => b.addEventListener('click', () => {
  if (b.dataset.mode === ruleMode) return;
  if (b.dataset.mode === 'whitelist' && !confirm('切换为白名单模式：仅白名单内已启用的网址可访问，其余全部拦截。\n（只修改草稿，需点「保存并下发」生效）')) return;
  setRuleModeUI(b.dataset.mode);
}));
// 全选 / 取消全选当前名单的规则（勾选 = 启用）。
// 有搜索词时只作用于当前筛选出的规则，无搜索词时作用于全部规则。
// 不依赖复选框翻转后的 checked 值：只要还有未勾选的就全部勾上，否则全部取消，
// 这样从"半选"状态点一下一定是"全选"，不会出现方向相反的结果。
$('ruleSelAll').addEventListener('change', () => {
  const list = ruleDraft[ruleMode];
  if (!list || !list.items.length) return;
  const target = ruleVisibleItems(list).map(x => x.p);
  if (!target.length) return;
  const hasUnchecked = target.some(p => list.disabled.has(p));
  if (hasUnchecked) target.forEach(p => list.disabled.delete(p));
  else target.forEach(p => list.disabled.add(p));
  renderRuleList();
  updateRuleDirtyUI();
});
// 已添加规则列表的模糊搜索（本地筛选，不发请求）：按规则文本包含匹配，不区分大小写。
let ruleSearchTimer = null;
$('ruleListSearch').addEventListener('input', () => {
  clearTimeout(ruleSearchTimer);
  ruleSearchTimer = setTimeout(renderRuleList, 120);
});
// 把输入框内容规范化为规则文本：已带 kw: 前缀原样保留，否则按域名/路径规则处理（小写、去协议与末尾斜杠）
function normalizeRuleInput(raw, asKeyword) {
  let v = String(raw || '').trim();
  if (!v) return '';
  if (asKeyword || /^kw:/i.test(v)) {
    const kw = v.replace(/^kw:/i, '').trim();
    return kw.length >= 2 ? 'kw:' + kw : '';
  }
  v = v.replace(/^[a-z]+:\/\//i, '').replace(/^\/+/, '');
  v = v.split(/[?#]/)[0].replace(/\/+$/, '');
  return v.toLowerCase();
}
// addRuleInput 把输入框里的内容加入当前名单草稿（默认勾选启用）；支持用逗号 / 空格 / 换行分隔一次加入多条
function addRuleInput(asKeyword) {
  if (ruleMode === 'open') return toast('当前为开放模式，请先切换到黑名单 / 白名单模式', false);
  const raw = $('ruleAddInput').value;
  const parts = raw.split(/[\n,，;；\s]+/).map(x => x.trim()).filter(Boolean);
  if (!parts.length) return toast('请输入要加入' + ruleListLabel(ruleMode) + '的网址或关键字', false);
  const list = ruleDraft[ruleMode];
  const existing = new Set(list.items.map(x => x.toLowerCase()));
  const add = [];
  for (const part of parts) {
    const v = normalizeRuleInput(part, asKeyword);
    if (!v) { toast('关键字至少 2 个字符：' + part, false); continue; }
    if (existing.has(v.toLowerCase())) continue;
    existing.add(v.toLowerCase());
    add.push(v);
  }
  if (!add.length) return toast('输入的规则已存在于' + ruleListLabel(ruleMode) + '中', false);
  list.items.push(...add);
  add.forEach(v => list.disabled.delete(v)); // 新加入的规则默认启用
  $('ruleAddInput').value = '';
  renderRuleList();
  updateRuleDirtyUI();
  toast('已加入' + ruleListLabel(ruleMode) + ' ' + add.length + ' 条并启用（未保存），点击「保存并下发」生效', true);
}
$('ruleAddBtn').addEventListener('click', () => addRuleInput(false));
$('ruleKwAdd').addEventListener('click', () => addRuleInput(true));
$('ruleAddInput').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); addRuleInput(false); } });
async function load() {
  try {
    const d = await api('/api/rules');
    serverVersion = d.version;
    // 新版接口返回两份独立名单 + 各自的停用列表；兼容旧接口（只有 rules 单名单、没有 disabled_*）
    const savedMode = (d.rule_mode === 'whitelist' || d.rule_mode === 'open') ? d.rule_mode : 'blacklist';
    const blItems = d.blacklist || (savedMode === 'blacklist' ? (d.rules || []) : []);
    const wlItems = d.whitelist || (savedMode === 'whitelist' ? (d.rules || []) : []);
    const blDis = d.disabled_blacklist || [], wlDis = d.disabled_whitelist || [];
    ruleDraft = { blacklist: newRuleList(blItems, blDis), whitelist: newRuleList(wlItems, wlDis) };
    ruleSaved = { mode: savedMode, blacklist: newRuleList(blItems, blDis), whitelist: newRuleList(wlItems, wlDis) };
    $('pillVer').textContent = '规则 v' + d.version;
    $('aboutRuleVer').textContent = 'v' + d.version;
    setRuleModeUI(savedMode);
    updateRuleDirtyUI();
  } catch (e) {
    if (authed) toast('加载规则失败：' + e.message, false);
  }
}
$('save').addEventListener('click', async () => {
  if (ruleMode === 'whitelist' && !confirm('当前为白名单模式：仅白名单内已启用的网址可访问，其余全部拦截。\n确定保存并下发？')) return;
  if (ruleMode === 'open' && !confirm('当前为开放模式：全部放行，不拦截任何网址（两份名单保留）。\n确定保存并下发？')) return;
  try {
    const d = await api('/api/rules', {method: 'POST', body: JSON.stringify({
      mode: ruleMode,
      blacklist: ruleDraft.blacklist.items.slice(),
      whitelist: ruleDraft.whitelist.items.slice(),
      disabled_blacklist: [...ruleDraft.blacklist.disabled],
      disabled_whitelist: [...ruleDraft.whitelist.disabled],
    })});
    serverVersion = d.version;
    toast('已保存并下发（v' + d.version + '，' + ruleModeLabel(d.rule_mode || ruleMode) + '），学生端立即生效', true);
    await load();
  } catch (e) {
    toast('保存失败：' + e.message, false);
  }
});
$('reload').addEventListener('click', load);

// 把网址转换为规则文本：统一按域名（hostname）生成，对 https 站点同样生效；
// 需要精确到路径的规则可在左侧列表上方的输入框手动写 a.com/path。
// 把访问记录中的域名聚合项转换为规则：picker 的 r.url 本身就是域名（见 loadPicker），直接小写返回；
// 只有当传入的是带协议的完整网址时才取 hostname。空值返回 ''（由 appendRules 统一提示）。
function urlToRule(u) {
  const s = String(u || '').trim();
  if (!s) return '';
  if (!s.includes('://')) return s.toLowerCase();
  try {
    return new URL(s).hostname.toLowerCase();
  } catch { return ''; }
}
// appendRules 把规则追加到指定名单的本地草稿（ruleMode 或 modeOpt 指定的名单），**默认勾选启用**。
// 只修改草稿并标记"未保存"，绝不自动保存/下发，需教师再点「保存并下发」生效。
function appendRules(lines, okMsg, modeOpt) {
  const target = (modeOpt === 'whitelist' || modeOpt === 'blacklist') ? modeOpt : ruleMode;
  const list = ruleDraft[target];
  const existing = new Set(list.items.map(x => x.toLowerCase()));
  const add = [];
  for (const l of lines) {
    const v = String(l || '').trim();
    if (!v) continue;
    const k = v.toLowerCase();
    if (existing.has(k)) continue;
    existing.add(k);
    add.push(v);
  }
  if (!add.length) {
    // 一条都没加成：区分"已在名单里"与"所选域名无效"两种情况，给出准确提示
    const allExist = lines.some(l => String(l || '').trim() && existing.has(String(l).trim().toLowerCase()));
    toast(allExist ? '所选规则已存在于' + ruleListLabel(target) + '中' : '所选记录无法识别为有效域名，未添加', false);
    return 0;
  }
  list.items.push(...add);
  add.forEach(v => list.disabled.delete(v)); // 添加到黑名单即自动启用（勾选）
  renderRuleList();
  updateRuleDirtyUI();
  const prefix = okMsg || ('已加入' + ruleListLabel(target));
  toast(prefix + ' ' + add.length + ' 条并启用（未保存），请到「网址名单」页点击「保存并下发」生效', true);
  return add.length;
}

// 规则页的访问记录选取器（支持勾选多条、跨页保留、全选）
let pickerRows = [], pickerPage = 1, pickerSel = new Set(), pickerSearchTimer = null;
function updatePickerUI() {
  const wl = ruleMode === 'whitelist';
  const n = pickerSel.size;
  const add = $('pickerAdd');
  if (add) add.textContent = (wl ? '添加到白名单' : '添加到黑名单') + (n ? `（${n}）` : '');
  const badge = $('pickerModeBadge');
  if (badge) { badge.textContent = wl ? '白名单' : '黑名单'; badge.className = 'badge ' + (wl ? 'accent' : 'danger'); }
  const info = $('pickerSelInfo');
  if (info) info.textContent = n ? '已选 ' + n + ' 条' : '未选择';
}
function syncPickerSelAll() {
  const all = $('pickerSelAll');
  if (!all) return;
  const total = pickerRows.length;
  const picked = pickerRows.filter(r => pickerSel.has(r.url)).length;
  all.checked = total > 0 && picked === total;
  all.indeterminate = picked > 0 && picked < total;
  all.disabled = total === 0;
}
async function loadPicker() {
  if (!authed) return;
  try {
    const kw = $('pickerSearch').value.trim();
    // 按域名搜索（服务端 summary 接口支持 q 按域名包含匹配），只列一级域名，与「添加黑名单只加域名」一致
    const d = await api('/api/urls/summary?q=' + encodeURIComponent(kw));
    const map = new Map();
    for (const it of (d.items || [])) {
      map.set(it.domain, {url: it.domain, host: it.domain, browser: '', students: new Set(Array(it.students || 0)), last: it.last});
    }
    pickerRows = [...map.values()].sort((a, b) => (b.last || '').localeCompare(a.last || ''));
    for (const k of [...pickerSel]) if (!map.has(k)) pickerSel.delete(k);
    const pages = Math.max(1, Math.ceil(pickerRows.length / 10));
    if (pickerPage > pages) pickerPage = pages;
    if (pickerPage < 1) pickerPage = 1;
    renderPicker();
  } catch {}
}
function renderPicker() {
  const box = $('pickerList');
  const per = 10;
  const pages = Math.max(1, Math.ceil(pickerRows.length / per));
  if (pickerPage > pages) pickerPage = pages;
  if (pickerPage < 1) pickerPage = 1;
  const rows = pickerRows.slice((pickerPage - 1) * per, pickerPage * per);
  $('pickerCount').textContent = pickerRows.length + ' 条';
  updatePickerUI();
  if (!rows.length) {
    box.innerHTML = '<div class="empty-state">暂无匹配的访问记录</div>';
    syncPickerSelAll();
    return;
  }
  box.innerHTML = rows.map(r => `
    <label class="picker-item">
      <input type="checkbox" class="chk picker-chk" data-url="${esc(r.url)}" ${pickerSel.has(r.url) ? 'checked' : ''} />
      <span class="picker-url" title="${esc(r.url)}">${esc(r.url)}</span>
      <span class="picker-meta">${r.students.size} 台${r.last ? ' · ' + timeAgo(r.last) : ''}</span>
    </label>`).join('') +
    (pages > 1 ? `<div class="pager" style="padding:6px 10px;">
      <span>第 ${pickerPage}/${pages} 页</span><span class="sp"></span>
      <button type="button" data-pk="prev" ${pickerPage <= 1 ? 'disabled' : ''}>上一页</button>
      <button type="button" data-pk="next" ${pickerPage >= pages ? 'disabled' : ''}>下一页</button>
    </div>` : '');
  box.querySelectorAll('.picker-chk').forEach(c => c.addEventListener('change', () => {
    c.checked ? pickerSel.add(c.dataset.url) : pickerSel.delete(c.dataset.url);
    updatePickerUI();
    syncPickerSelAll();
  }));
  box.querySelectorAll('button[data-pk]').forEach(b => b.addEventListener('click', () => {
    pickerPage += b.dataset.pk === 'next' ? 1 : -1;
    renderPicker();
  }));
  syncPickerSelAll();
}
$('pickerSearch').addEventListener('input', () => { clearTimeout(pickerSearchTimer); pickerSearchTimer = setTimeout(loadPicker, 300); });
$('pickerReload').addEventListener('click', loadPicker);
$('pickerSelAll').addEventListener('change', () => {
  const on = $('pickerSelAll').checked;
  for (const r of pickerRows) on ? pickerSel.add(r.url) : pickerSel.delete(r.url);
  renderPicker();
});
$('pickerAdd').addEventListener('click', () => {
  if (!pickerSel.size) return toast('请先勾选要添加的访问记录', false);
  if (ruleMode === 'open') return toast('当前为开放模式，请先切换到黑名单 / 白名单模式', false);
  const n = appendRules([...pickerSel].map(urlToRule), '已加入' + ruleListLabel(ruleMode), ruleMode);
  if (n) { pickerSel.clear(); renderPicker(); }
});

