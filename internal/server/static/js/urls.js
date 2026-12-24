/*
 * url-block 管理页脚本 —— urls.js —— 网页访问监控 / 监控白名单
 * 由 admin.html 拆分而来；各文件按 admin.html 中的引用顺序加载，共用全局作用域。
 * 模块间调用关系：core.js 提供工具与路由；各业务模块由 showView / 轮询 / boot.js 驱动。
 */
// ==================== 网页访问监控（按根域名统计） ====================
let urlSummary = [], urlSelected = '', urlDetailRows = [];
let urlSelStudents = new Set();
let urlDetailPage = 1;
const urlDetailPageSize = 20;
let urlSearchTimer = null;
let urlRuleMode = 'blacklist'; // 当前网址名单模式（来自 /api/urls/summary），决定详情按钮加入哪个名单
// 子页签：访问监控 / 监控白名单（监控白名单独立成页，避免藏在页面底部）
let urlTab = 'monitor';
function setUrlTab(tab) {
  urlTab = tab === 'whitelist' ? 'whitelist' : 'monitor';
  document.querySelectorAll('#urlTabs button').forEach(b => b.classList.toggle('on', b.dataset.utab === urlTab));
  $('urlTabMonitor').style.display = urlTab === 'monitor' ? '' : 'none';
  $('urlTabWhitelist').style.display = urlTab === 'whitelist' ? '' : 'none';
  if (urlTab === 'whitelist') loadUrlIgnore();
}
document.querySelectorAll('#urlTabs button').forEach(b => b.addEventListener('click', () => setUrlTab(b.dataset.utab)));
let urlIgnore = [], urlIgnoreSaved = [];
let urlIgnoreSel = new Set(), urlIgnorePage = 1, urlIgnoreSearchTimer = null;
const urlIgnorePageSize = 20;
function urlIgnoreDirty() { return JSON.stringify(urlIgnore) !== JSON.stringify(urlIgnoreSaved); }
// ignoreKind 判断关键字类型：以 / 开头为路径，含 . 为域名，否则为普通关键字。
function ignoreKind(k) {
  if (k.startsWith('/')) return '<span class="badge">路径</span>';
  if (k.indexOf('.') >= 0) return '<span class="badge accent">域名</span>';
  return '<span class="badge muted">关键字</span>';
}
function filteredUrlIgnore() {
  const q = ($('urlIgnoreSearch').value || '').trim().toLowerCase();
  const idx = urlIgnore.map((k, i) => ({k, i}));
  return q ? idx.filter(x => x.k.includes(q)) : idx;
}
function renderUrlIgnore() {
  const body = $('urlIgnoreBody');
  $('urlIgnoreCount').textContent = urlIgnore.length + ' 个关键字';
  $('urlIgnoreTabCount').textContent = urlIgnore.length;
  $('urlIgnoreTabCount').className = 'badge' + (urlIgnore.length ? ' accent' : '');
  $('urlIgnoreDirty').style.display = urlIgnoreDirty() ? 'inline' : 'none';
  const rows = filteredUrlIgnore();
  const pages = Math.max(1, Math.ceil(rows.length / urlIgnorePageSize));
  if (urlIgnorePage > pages) urlIgnorePage = pages;
  if (urlIgnorePage < 1) urlIgnorePage = 1;
  const slice = rows.slice((urlIgnorePage - 1) * urlIgnorePageSize, urlIgnorePage * urlIgnorePageSize);
  const searched = !!($('urlIgnoreSearch').value || '').trim();
  $('urlIgnoreInfo').textContent = rows.length !== urlIgnore.length ? `筛选出 ${rows.length} 条 / 共 ${urlIgnore.length} 条` : '';
  if (!slice.length) {
    body.innerHTML = `<tr><td colspan="4" class="empty">${searched ? '没有匹配的关键字' : '监控白名单为空：学生机上打开的网页都会记录并显示'}</td></tr>`;
  } else {
    const start = (urlIgnorePage - 1) * urlIgnorePageSize;
    body.innerHTML = slice.map((x, n) => `<tr data-idx="${x.i}" data-k="${esc(x.k)}">
      <td class="col-chk"><input type="checkbox" class="chk ig-chk" data-k="${esc(x.k)}" /></td>
      <td><span style="font-family:var(--mono);font-size:12.5px;">${esc(x.k)}</span></td>
      <td>${ignoreKind(x.k)}</td>
      <td><div class="ops"><button class="btn xs danger ig-del" data-k="${esc(x.k)}" title="从监控白名单移出">移出</button></div></td>
    </tr>`).join('');
  }
  $('urlIgnorePagerInfo').textContent = rows.length ? `共 ${rows.length} 条 · 第 ${urlIgnorePage}/${pages} 页` : '';
  $('urlIgnorePrev').disabled = urlIgnorePage <= 1;
  $('urlIgnoreNext').disabled = urlIgnorePage >= pages;
  body.querySelectorAll('.ig-chk').forEach(c => c.addEventListener('change', () => {
    c.checked ? urlIgnoreSel.add(c.dataset.k) : urlIgnoreSel.delete(c.dataset.k);
    syncUrlIgnoreSelection();
  }));
  body.querySelectorAll('.ig-del').forEach(b => b.addEventListener('click', () => {
    urlIgnore = urlIgnore.filter(x => x !== b.dataset.k);
    urlIgnoreSel.delete(b.dataset.k);
    renderUrlIgnore();
  }));
  syncUrlIgnoreSelection();
}
function syncUrlIgnoreSelection() {
  const body = $('urlIgnoreBody');
  body.querySelectorAll('tr[data-k]').forEach(tr => {
    const on = urlIgnoreSel.has(tr.dataset.k);
    const c = tr.querySelector('.ig-chk');
    if (c) c.checked = on;
    tr.classList.toggle('sel-row', on);
  });
  const all = $('urlIgnoreSelAll');
  const chks = body.querySelectorAll('.ig-chk');
  const checked = [...chks].filter(c => c.checked).length;
  all.checked = chks.length > 0 && checked === chks.length;
  all.indeterminate = checked > 0 && checked < chks.length;
  all.disabled = chks.length === 0;
  $('urlIgnoreSelCount').textContent = urlIgnoreSel.size;
  $('urlIgnoreBulkBar').classList.toggle('show', urlIgnoreSel.size > 0);
}
async function loadUrlIgnore() {
  if (!authed) return;
  try {
    const d = await api('/api/urls/ignore');
    urlIgnore = d.keywords || [];
    urlIgnoreSaved = [...urlIgnore];
    renderUrlIgnore();
  } catch {}
}
function addUrlIgnore() {
  const raw = $('urlIgnoreInput').value;
  const parts = raw.split(/[\n,，;；]+/).map(x => x.trim()).filter(Boolean);
  if (!parts.length) return toast('请输入要加入监控白名单的网址或关键字', false);
  let added = 0;
  for (const p of parts) {
    const k = p.toLowerCase();
    if (k.length > 200) { toast('关键字过长（最多 200 字符）', false); continue; }
    if (urlIgnore.some(x => x.toLowerCase() === k)) continue;
    urlIgnore.push(k);
    added++;
  }
  $('urlIgnoreInput').value = '';
  renderUrlIgnore();
  if (added) toast('已添加 ' + added + ' 条到监控白名单（未保存），点击「保存并下发」生效', true);
}
async function saveUrlIgnore() {
  try {
    const d = await api('/api/urls/ignore', {method: 'POST', body: JSON.stringify({keywords: urlIgnore})});
    urlIgnore = d.keywords || urlIgnore;
    urlIgnoreSaved = [...urlIgnore];
    renderUrlIgnore();
    toast('监控白名单已保存并下发（' + urlIgnore.length + ' 条），学生机立即生效', true);
    await loadUrls();
  } catch (e) { toast('保存失败：' + e.message, false); }
}
$('urlIgnoreAdd').addEventListener('click', addUrlIgnore);
$('urlIgnoreInput').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); addUrlIgnore(); } });
$('urlIgnoreSave').addEventListener('click', saveUrlIgnore);
$('urlIgnoreReset').addEventListener('click', () => { urlIgnore = [...urlIgnoreSaved]; urlIgnoreSel.clear(); renderUrlIgnore(); });
$('urlIgnoreSearch').addEventListener('input', () => {
  clearTimeout(urlIgnoreSearchTimer);
  urlIgnoreSearchTimer = setTimeout(() => { urlIgnorePage = 1; renderUrlIgnore(); }, 200);
});
$('urlIgnorePrev').addEventListener('click', () => { urlIgnorePage = Math.max(1, urlIgnorePage - 1); renderUrlIgnore(); });
$('urlIgnoreNext').addEventListener('click', () => { urlIgnorePage++; renderUrlIgnore(); });
$('urlIgnoreSelAll').addEventListener('change', () => {
  const on = $('urlIgnoreSelAll').checked;
  $('urlIgnoreBody').querySelectorAll('.ig-chk').forEach(c => {
    on ? urlIgnoreSel.add(c.dataset.k) : urlIgnoreSel.delete(c.dataset.k);
  });
  renderUrlIgnore();
});
$('urlIgnoreSelClear').addEventListener('click', () => { urlIgnoreSel.clear(); renderUrlIgnore(); });
$('urlIgnoreRemoveSel').addEventListener('click', () => {
  if (!urlIgnoreSel.size) return;
  urlIgnore = urlIgnore.filter(k => !urlIgnoreSel.has(k));
  urlIgnoreSel.clear();
  renderUrlIgnore();
  toast('已移出所选关键字（未保存），点击「保存并下发」生效', true);
});
// 监控白名单（只影响网页访问监控的显示/关闭窗口）与网址白名单（学生允许访问）是两份独立名单
function domainInMonitorWhitelist(domain) {
  const d = String(domain || '').toLowerCase();
  return !!d && urlIgnore.some(k => k && d.includes(k));
}
function addDomainToMonitorWhitelist(domain) {
  const k = String(domain || '').toLowerCase().trim();
  if (!k) return;
  if (domainInMonitorWhitelist(k)) return toast('该域名已在监控白名单中', true);
  urlIgnore.push(k);
  renderUrlIgnore();
  renderUrlDetail();
  toast('已加入监控白名单草稿（未保存），请在「监控白名单」卡片点击「保存并下发」生效', true);
}

function browserLabel(b) {
  if (b === 'chrome') return '<span class="browser-tag chrome">Chrome</span>';
  if (b === 'edge') return '<span class="browser-tag edge">Edge</span>';
  return '<span class="browser-tag web">代理</span>';
}
async function loadUrls() {
  if (!authed) return;
  try {
    const q = ($('urlSearch').value || '').trim();
    const d = await api('/api/urls/summary?q=' + encodeURIComponent(q));
    urlSummary = d.items || [];
    if (d.rule_mode) urlRuleMode = d.rule_mode === 'whitelist' ? 'whitelist' : (d.rule_mode === 'open' ? 'open' : 'blacklist');
    const stu = urlStuSelected ? urlStuRows.find(s => s.id === urlStuSelected) : null;
    const doms = (stu ? urlSummary.filter(it => stu.domains.includes(it.domain)) : urlSummary).map(x => x.domain);
    if (!urlSelected || !doms.includes(urlSelected)) {
      urlSelected = doms.length ? doms[0] : '';
      urlDetailPage = 1;
      urlSelStudents.clear();
    }
    $('navUrlCount').textContent = urlSummary.length;
    $('ovUrls').textContent = urlSummary.length;
    renderUrlSummary();
    await loadUrlDetail();
    if (activeView === 'urls') await loadUrlStudents();
  } catch {}
}
// ---- 学生机访问概览（上方表）：每台学生机当前访问的域名 ----
let urlStuRows = [], urlStuPage = 1, urlStuSelected = '';
const urlStuPageSize = 20;
let urlStuSearchTimer = null;
async function loadUrlStudents() {
  try {
    const d = await api('/api/urls');
    const byStu = new Map();
    for (const r of (d.rows || [])) {
      let s = byStu.get(r.id);
      if (!s) {
        s = {id: r.id, student: r.name || shortID(r.id), ip: r.ip || '', online: !!r.online,
             domains: new Map(), visits: 0, last: ''};
        byStu.set(r.id, s);
      }
      const dom = r.url ? (r.url.match(/^[a-z]+:\/\/([^\/?#]+)/i) || [])[1] : '';
      if (dom) s.domains.set(dom.toLowerCase(), true);
      s.visits += r.count;
      if (!s.last || r.last > s.last) s.last = r.last;
      if (r.name) s.student = r.name;
      if (r.online) s.online = true;
    }
    urlStuRows = [...byStu.values()].map(s => ({
      id: s.id, student: s.student, ip: s.ip, online: s.online,
      domains: [...s.domains.keys()], visits: s.visits, last: s.last
    }));
    urlStuRows.sort((a, b) => (b.online - a.online) || (b.visits - a.visits) || a.student.localeCompare(b.student, 'zh-Hans-CN'));
    renderUrlStudents();
  } catch {}
}
// 学生机访问概览：点击表头排序（比较器统一为升序语义，方向由 dir 控制；默认在线优先、访问次数多在前）
const URL_STU_SORTERS = {
  student: (a, b) => a.student.localeCompare(b.student, 'zh-Hans-CN'),
  ip: (a, b) => ipCompare(a.ip, b.ip),
  online: (a, b) => (a.online ? 1 : 0) - (b.online ? 1 : 0),
  domains: (a, b) => a.domains.length - b.domains.length,
  last: (a, b) => new Date(a.last || 0) - new Date(b.last || 0),
};
const urlStuSort = {key: 'online', dir: -1};
function renderUrlStudents() {
  const body = $('urlStuBody');
  const q = ($('urlStuSearch').value || '').trim().toLowerCase();
  const cmp = URL_STU_SORTERS[urlStuSort.key] || URL_STU_SORTERS.online;
  const rows = urlStuRows.filter(s => !q || (s.student + ' ' + s.ip).toLowerCase().includes(q))
    .sort((a, b) =>
      (cmp(a, b) * urlStuSort.dir) ||
      ((b.online ? 1 : 0) - (a.online ? 1 : 0)) ||
      a.student.localeCompare(b.student, 'zh-Hans-CN'));
  $('urlStuCount').textContent = rows.length + ' 台有访问';
  const pages = Math.max(1, Math.ceil(rows.length / urlStuPageSize));
  if (urlStuPage > pages) urlStuPage = pages;
  if (urlStuPage < 1) urlStuPage = 1;
  const slice = rows.slice((urlStuPage - 1) * urlStuPageSize, urlStuPage * urlStuPageSize);
  if (!slice.length) {
    body.innerHTML = `<tr><td colspan="6" class="empty">${q ? '没有匹配的学生机' : '暂无学生机访问记录'}</td></tr>`;
  } else {
    body.innerHTML = slice.map(s => {
      const cur = s.domains.length ? s.domains.slice(0, 3).map(esc).join('、') + (s.domains.length > 3 ? ` 等 ${s.domains.length} 个` : '') : '<span class="hint">-</span>';
      const hitDomain = urlSelected && s.domains.includes(urlSelected);
      return `<tr data-id="${esc(s.id)}" class="url-stu-row ${urlStuSelected === s.id ? 'sel-row' : ''}" title="点击在下方按域名统计中查看该学生机">
        <td><div class="ellip">${esc(s.student)}</div></td>
        <td class="id-cell">${esc(s.ip || '-')}</td>
        <td><span class="dot ${s.online ? 'on' : 'off'}"></span>${s.online ? '在线' : '离线'}</td>
        <td class="ellip" style="font-family:var(--mono);font-size:12px;">${cur}${hitDomain ? ' <span class="badge accent" title="访问了当前选中的域名">●</span>' : ''}</td>
        <td>${s.domains.length}</td>
        <td class="cell-sub" style="margin:0;">${timeAgo(s.last)}</td>
      </tr>`;
    }).join('');
  }
  $('urlStuPagerInfo').textContent = rows.length ? `共 ${rows.length} 台 · 第 ${urlStuPage}/${pages} 页` : '';
  $('urlStuPrev').disabled = urlStuPage <= 1;
  $('urlStuNext').disabled = urlStuPage >= pages;
  body.querySelectorAll('.url-stu-row').forEach(tr => tr.addEventListener('click', () => {
    urlStuSelected = urlStuSelected === tr.dataset.id ? '' : tr.dataset.id;
    renderUrlStudents();
    // 选中学生机后，下方域名列表按该学生机访问过的域名过滤
    $('urlSearch').value = '';
    urlSelected = '';
    urlDetailPage = 1;
    loadUrls();
  }));
}
bindHeaderSort($('urlStuBody').closest('table'), urlStuSort,
  () => { urlStuPage = 1; renderUrlStudents(); }, {online: -1, domains: -1, last: -1});
$('urlStuSearch').addEventListener('input', () => {
  clearTimeout(urlStuSearchTimer);
  urlStuSearchTimer = setTimeout(() => { urlStuPage = 1; renderUrlStudents(); }, 200);
});
$('urlStuPrev').addEventListener('click', () => { urlStuPage = Math.max(1, urlStuPage - 1); renderUrlStudents(); });
$('urlStuNext').addEventListener('click', () => { urlStuPage++; renderUrlStudents(); });
function renderUrlSummary() {
  const box = $('urlMasterList');
  // 选中了某台学生机时，只显示该机访问过的域名
  const stu = urlStuSelected ? urlStuRows.find(s => s.id === urlStuSelected) : null;
  const items = stu ? urlSummary.filter(it => stu.domains.includes(it.domain)) : urlSummary;
  $('urlDomainCount').textContent = items.length + ' 个域名' + (stu ? `（${esc(stu.student)}）` : '');
  if (!items.length) {
    box.innerHTML = `<div class="master-empty">${stu ? '该学生机暂无访问记录' : (($('urlSearch').value || '').trim() ? '没有匹配的域名' : '暂无访问记录，学生机打开网页后自动出现')}</div>`;
    return;
  }
  box.innerHTML = items.map(it => `
    <div class="master-item ${it.domain === urlSelected ? 'active' : ''}" data-domain="${esc(it.domain)}" title="${esc(it.domain)}">
      <span class="master-name" style="font-family:var(--mono);font-size:12.5px;">${esc(it.domain)}</span>
      <span class="master-meta">${it.students} 台 · ${it.visits} 次</span>
    </div>`).join('');
  box.querySelectorAll('.master-item').forEach(el => el.addEventListener('click', () => {
    if (urlSelected === el.dataset.domain) return;
    urlSelected = el.dataset.domain;
    urlDetailPage = 1;
    urlSelStudents.clear();
    renderUrlSummary();
    loadUrlDetail();
    renderUrlStudents();
  }));
}
async function loadUrlDetail() {
  if (!urlSelected) {
    urlDetailRows = [];
    renderUrlDetail();
    return;
  }
  try {
    const d = await api('/api/urls?domain=' + encodeURIComponent(urlSelected));
    const byStu = new Map();
    for (const r of (d.rows || [])) {
      let s = byStu.get(r.id);
      if (!s) {
        s = {id: r.id, student: r.name || shortID(r.id), ip: r.ip || '', online: !!r.online,
             visits: 0, pages: 0, urls: new Set(), browsers: new Set(), last: ''};
        byStu.set(r.id, s);
      }
      s.visits += r.count;
      s.urls.add(r.url);
      if (r.browser) s.browsers.add(r.browser);
      if (!s.last || r.last > s.last) s.last = r.last;
      if (r.name) s.student = r.name;
      if (r.online) s.online = true;
    }
    urlDetailRows = [...byStu.values()].map(s => ({
      id: s.id, student: s.student, ip: s.ip, online: s.online,
      visits: s.visits, pages: s.urls.size, browsers: [...s.browsers], last: s.last
    }));
    urlDetailRows.sort((a, b) => (b.online - a.online) || (b.visits - a.visits) || a.student.localeCompare(b.student, 'zh-Hans-CN'));
    renderUrlDetail();
  } catch {}
}
// 域名明细（访问该域名的学生机）：点击表头排序，比较器统一为升序语义；默认在线优先、访问次数多在前
const URL_DETAIL_SORTERS = {
  student: (a, b) => a.student.localeCompare(b.student, 'zh-Hans-CN'),
  visits: (a, b) => a.visits - b.visits,
  pages: (a, b) => a.pages - b.pages,
  last: (a, b) => new Date(a.last || 0) - new Date(b.last || 0),
};
const urlDetailSort = {key: 'visits', dir: -1};
function renderUrlDetail() {
  const head = $('urlDetailHead');
  const body = $('urlBody');
  const domain = urlSelected;
  if (!domain) {
    head.innerHTML = '<span class="hint">点击左侧域名，查看访问过该域名的学生机</span>';
    body.innerHTML = '<tr><td colspan="7" class="empty">暂无数据</td></tr>';
    $('urlPagerInfo').textContent = '';
    $('urlPrev').disabled = $('urlNext').disabled = true;
    $('urlBulkBar').classList.remove('show');
    return;
  }
  const total = urlDetailRows.length;
  const totalVisits = urlDetailRows.reduce((s, r) => s + r.visits, 0);
  const cmp = URL_DETAIL_SORTERS[urlDetailSort.key] || URL_DETAIL_SORTERS.visits;
  const sorted = urlDetailRows.slice().sort((a, b) =>
    (cmp(a, b) * urlDetailSort.dir) ||
    ((b.online ? 1 : 0) - (a.online ? 1 : 0)) ||
    a.student.localeCompare(b.student, 'zh-Hans-CN'));
  const pages = Math.max(1, Math.ceil(total / urlDetailPageSize));
  if (urlDetailPage > pages) urlDetailPage = pages;
  if (urlDetailPage < 1) urlDetailPage = 1;
  const rows = sorted.slice((urlDetailPage - 1) * urlDetailPageSize, urlDetailPage * urlDetailPageSize);
  const ids = new Set(urlDetailRows.map(r => r.id));
  for (const id of [...urlSelStudents]) if (!ids.has(id)) urlSelStudents.delete(id);
  const wl = urlRuleMode === 'whitelist';
  const urlListTarget = wl ? '白名单' : '黑名单';
  const ruleBtnLabel = wl ? '加入网址白名单（允许访问）' : '加入网址黑名单';
  const ruleBtnTitle = wl
    ? '加入「网址白名单」：学生允许访问的页面（与监控白名单无关），需到「网址白名单」页点击「保存并下发」'
    : '加入「网址黑名单」：需要拦截的网址（与监控白名单无关），需到「网址黑名单」页点击「保存并下发」';
  const inMonWl = domainInMonitorWhitelist(domain);
  head.innerHTML = `<span class="detail-title" style="font-family:var(--mono);font-size:14px;">${esc(domain)}</span>
    <span class="badge accent">${total} 台学生机访问</span>
    <span class="badge muted">共 ${totalVisits} 次</span>
    <span class="sp"></span>
    <button class="btn sm" id="urlDetailIgnore" type="button" ${inMonWl ? 'disabled' : ''} title="加入「监控白名单」：该域名默认不在监控列表显示，批量关闭窗口时也不会出现；需在「监控白名单」卡片点击「保存并下发」">${inMonWl ? '已在监控白名单' : '加入监控白名单'}</button>
    <button class="btn sm ${wl ? 'primary' : 'danger'}" id="urlDetailRule" type="button" title="${ruleBtnTitle}">${ruleBtnLabel}</button>`;
  $('urlDetailRule').addEventListener('click', () => appendRules([domain], '已加入' + urlListTarget, urlRuleMode));
  $('urlDetailIgnore').addEventListener('click', () => addDomainToMonitorWhitelist(domain));
  if (!rows.length) {
    body.innerHTML = '<tr><td colspan="7" class="empty">当前没有学生机访问该域名</td></tr>';
  } else {
    body.innerHTML = rows.map(r => `<tr data-id="${esc(r.id)}">
      <td class="col-chk"><input type="checkbox" class="chk url-chk" data-id="${esc(r.id)}" /></td>
      <td><div class="ellip" title="${esc(r.student)}">${esc(r.student)}</div><div class="cell-sub"><span class="dot ${r.online ? 'on' : 'off'}"></span>${esc(r.ip || '-')}</div></td>
      <td>${r.visits}</td>
      <td>${r.pages}</td>
      <td class="cell-sub" style="margin:0;">${timeAgo(r.last)}</td>
      <td>${r.browsers.map(browserLabel).join(' ')}</td>
      <td><div class="ops">
        <button class="btn xs danger url-close-one" data-id="${esc(r.id)}">关闭窗口</button>
      </div></td>
    </tr>`).join('');
  }
  $('urlPagerInfo').textContent = total ? `共 ${total} 台学生机 · 第 ${urlDetailPage}/${pages} 页` : '';
  $('urlPrev').disabled = urlDetailPage <= 1;
  $('urlNext').disabled = urlDetailPage >= pages;
  body.querySelectorAll('.url-chk').forEach(c => c.addEventListener('change', () => {
    c.checked ? urlSelStudents.add(c.dataset.id) : urlSelStudents.delete(c.dataset.id);
    syncUrlSelection();
  }));
  body.querySelectorAll('.url-close-one').forEach(b => b.addEventListener('click', () => {
    closeURLs([{id: b.dataset.id, url: 'https://' + urlSelected + '/'}]);
  }));
  syncUrlSelection();
}
function syncUrlSelection() {
  $('urlBody').querySelectorAll('tr[data-id]').forEach(tr => {
    const on = urlSelStudents.has(tr.dataset.id);
    const c = tr.querySelector('.url-chk');
    if (c) c.checked = on;
    tr.classList.toggle('sel-row', on);
  });
  const allChk = $('urlSelAll');
  const chks = $('urlBody').querySelectorAll('.url-chk');
  const checked = [...chks].filter(c => c.checked).length;
  allChk.checked = chks.length > 0 && checked === chks.length;
  allChk.indeterminate = checked > 0 && checked < chks.length;
  $('urlSelCount').textContent = urlSelStudents.size;
  $('urlBulkBar').classList.toggle('show', urlSelStudents.size > 0);
}
$('urlSelAll').addEventListener('change', () => {
  const on = $('urlSelAll').checked;
  $('urlBody').querySelectorAll('.url-chk').forEach(c => {
    on ? urlSelStudents.add(c.dataset.id) : urlSelStudents.delete(c.dataset.id);
    c.checked = on;
  });
  syncUrlSelection();
});
$('urlSelClear').addEventListener('click', () => { urlSelStudents.clear(); syncUrlSelection(); });
$('urlSearch').addEventListener('input', () => {
  clearTimeout(urlSearchTimer);
  urlSearchTimer = setTimeout(() => { urlDetailPage = 1; loadUrls(); }, 260);
});
bindHeaderSort($('urlBody').closest('table'), urlDetailSort,
  () => { urlDetailPage = 1; renderUrlDetail(); }, {visits: -1, pages: -1, last: -1});
$('urlPrev').addEventListener('click', () => { urlDetailPage = Math.max(1, urlDetailPage - 1); renderUrlDetail(); });
$('urlNext').addEventListener('click', () => { urlDetailPage++; renderUrlDetail(); });
async function closeURLs(targets) {
  if (!targets.length) return toast('请先选择要关闭窗口的学生机', false);
  const domain = urlSelected;
  if (!confirm(`确定关闭 ${targets.length} 台学生机上显示「${domain}」的 Chrome / Edge 窗口？`)) return;
  try {
    const d = await api('/api/urls/close', {method: 'POST', body: JSON.stringify({targets})});
    toast('已下发关闭窗口「' + domain + '」：' + d.targets + ' 个' + (d.skipped ? '，跳过离线 ' + d.skipped + ' 个' : ''), true);
    urlSelStudents.clear();
    syncUrlSelection();
    loadExecTasks();
  } catch (e) { toast('关闭窗口失败：' + e.message, false); }
}
$('urlCloseSel').addEventListener('click', () => {
  if (!urlSelected) return toast('请先选择域名', false);
  closeURLs([...urlSelStudents].map(id => ({id, url: 'https://' + urlSelected + '/'})));
});

