import {searchLibraries} from './file-search.js';
import {fileFilters} from './file-filters.js';
import {formatBytes} from './byte-size.js';
import {setLocalTime} from './local-time.js';
import {t} from './i18n.js';
import {visibleItems} from './folder-sizes.js';

function el(tag, cls, text = '') {
  const node = document.createElement(tag);
  node.className = cls;
  node.textContent = text;
  return node;
}

export function discover(host, mode, api) {
  const photos = mode === 'photos', storage = mode === 'storage';
  const header = el('header', 'discover-head');
  header.append(el('h1', '', t({photos: '相册', search: '全局搜索', storage: '存储空间'}[mode])));
  const status = el('p', 'discover-status', t('正在读取目录项…'));
  status.setAttribute('role', 'status');
  const problem = el('p', 'discover-error');
  problem.setAttribute('role', 'alert');
  const results = el('div', photos ? 'album' : 'discover-list');
  const more = el('button', 'discover-more', t('继续搜索'));
  more.hidden = true;
  const query = el('input', 'discover-query');
  query.type = 'search';
  query.placeholder = t(photos ? '搜索照片名称' : '搜索所有资料库');
  query.setAttribute('aria-label', query.placeholder);
  const filters = fileFilters(refresh, 'all');
  const scope = el('select', 'discover-scope');
  scope.setAttribute('aria-label', t('资料库范围'));
  scope.add(new Option(t('所有资料库'), ''));
  const summary = el('div', 'space-summary');
  host.classList.add('discover');
  if (!storage) header.append(query, scope);
  host.replaceChildren(header, storage ? summary : filters.controls, status, problem, results, more);
  filters.controls.hidden = photos;
  let libraries, timer, generation = 0;
  const thumbnails = visibleItems();
  const lifetime = new MutationObserver(() => {
    if (host.isConnected) return;
    clearTimeout(timer);
    thumbnails.reset();
    lifetime.disconnect();
  });
  lifetime.observe(host.parentNode, {childList:true});
  const restart = async () => {
    more.hidden = true;
    problem.textContent = '';
    try {
      libraries = await api.libraries();
      if (!host.isConnected) return;
      for (const lib of libraries) scope.add(new Option(lib.name, lib.id));
      if (storage) await showStorage();
      else refresh();
    } catch {
      status.textContent = t('未能读取文件列表，请重试。');
      more.textContent = t('重试');
      more.onclick = restart;
      more.hidden = false;
    }
  };
  query.oninput = event => { if (!event.isComposing) refresh(); };
  query.oncompositionend = scope.onchange = refresh;
  if (!photos && !storage) query.focus();
  void restart();

  function refresh() {
    if (!libraries) return;
    const current = ++generation;
    const active = () => current === generation && host.isConnected;
    clearTimeout(timer);
    thumbnails.reset();
    results.replaceChildren();
    more.hidden = true;
    problem.textContent = '';
    const term = query.value.trim();
    if (!libraries.length) { status.textContent = t('还没有资料库。'); return; }
    if (!photos && !storage && !term) { status.textContent = t('输入文件或文件夹名称。'); return; }
    status.textContent = t('正在查找…');
    const selected = libraries.filter(l => !scope.value || l.id === scope.value);
    const next = searchLibraries(selected, api.read, term, photos ? 'image' : storage ? 'file' : filters.type.value, filters.since());
    const failed = [], found = [];
    async function load() {
      more.disabled = true;
      status.textContent = t('正在查找…');
      const page = await next(active);
      if (!page || !active()) return;
      failed.push(...page.failed);
      if (failed.length) problem.textContent = t('未能读取：%s', failed.join('、'));
      if (storage) {
        found.push(...page.hits);
        found.sort((a,b) => Number(b.Size) - Number(a.Size));
        found.splice(20);
        results.replaceChildren(...found.map(fileRow));
      } else if (photos) {
        for (const file of page.hits) {
          if (!/\.(png|jpe?g|gif|webp)$/i.test(file.Name)) continue;
          found.push(file);
          insertPhoto(file);
        }
      } else {
        found.push(...page.hits);
        results.append(...page.hits.map(fileRow));
      }
      status.textContent = storage ? t('大文件 · 排名前 20') : t(photos ? '%s 张照片' : '%s 个匹配项', found.length);
      if (page.more) status.textContent += ' · ' + t('还有目录未搜索');
      else if (!found.length && !failed.length) status.textContent = t(photos ? '还没有匹配的照片。' : '没有匹配的项目。请更换关键词或调整筛选条件。');
      more.textContent = t('继续搜索');
      more.hidden = !page.more && !failed.length;
      more.disabled = false;
      if (!page.more && failed.length) {
        more.textContent = t('重试');
        more.onclick = refresh;
      }
    }
    more.onclick = load;
    timer = setTimeout(load, term ? 250 : 0);
  }

  function openControl(file, folder = false) {
    const control = el(api.href ? 'a' : 'button', folder ? 'discover-folder' : 'discover-open');
    control.file = file;
    if (api.href) {
      control.href = api.href(file, folder);
      if (!folder) control.classList.add('open-preview');
    }
    control.onclick = event => {
      if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
      if (folder) api.folder(file);
      else {
        const items = Array.from(results.querySelectorAll('.discover-open'), node => node.file);
        api.preview(file, items);
      }
    };
    if (api.href && !folder) control.onkeydown = event => {
      if (event.key === ' ' && !event.repeat) { event.preventDefault(); control.click(); }
    };
    return control;
  }

  function fileRow(file) {
    const row = el('div', 'discover-row');
    const folder = file.Type === 'Directory';
    const link = openControl(file, folder);
    const path = file.library.name + ' / ' + file.Path;
    const name = el('bdi', 'entry-name', file.Name);
    link.append(api.icon(file), name);
    const parent = file.Path.includes('/') ? file.Path.slice(0, file.Path.lastIndexOf('/')) : '.';
    const place = openControl({...file, Path: parent}, true);
    place.title = path;
    place.textContent = parent === '.' ? file.library.name : `${file.library.name} / ${parent}`;
    const info = el('div','result-info');
    info.append(link, place);
    const modified = document.createElement('time');
    setLocalTime(modified, file.ModifiedAt);
    row.append(info, el('span', '', folder ? t('文件夹') : formatBytes(file.Size)), modified);
    return row;
  }

  function insertPhoto(file) {
    const link = openControl(file);
    link.classList.add('album-photo');
    link.title = file.library.name + ' / ' + file.Path;
    link.setAttribute('aria-label', link.title);
    const img = new Image(384,384);
    img.alt = '';
    img.decoding = 'async';
    link.append(el('span','entry-name',file.Name));
    img.onload = () => link.prepend(img);
    thumbnails.watch(link, () => api.thumbnail(file), src => { if (src) img.src = src; });
    const date = new Date(file.ModifiedAt);
    const month = date.getFullYear()*12 + date.getMonth();
    let group = results.querySelector(`[data-month="${month}"]`);
    if (!group) {
      group = el('section','album-month');
      group.dataset.month = month;
      group.append(el('h2','',date.toLocaleDateString(document.documentElement.lang,{year:'numeric',month:'long'})),el('div','album-grid'));
      const older = Array.from(results.children).find(node => Number(node.dataset.month) < month);
      results.insertBefore(group, older || null);
    }
    const grid = group.lastElementChild;
    let lo = 0, hi = grid.childElementCount;
    while (lo < hi) {
      const middle = Math.floor((lo + hi) / 2);
      if (grid.children[middle].file.ModifiedAt < file.ModifiedAt) hi = middle;
      else lo = middle + 1;
    }
    grid.insertBefore(link, grid.children.item(lo));
  }

  async function showStorage() {
    const total = el('strong','space-total');
    const usage = el('div','space-usage');
    const current = el('p','');
    summary.append(el('p','',t('已用内容空间（含历史与回收站）')),total,current,usage,
      el('p','space-hint',t('可清理量按历史版本保留 1 天估算，已排除仍在使用的内容块。这里只预览，不会删除文件。')));
    let bytes = 0n, logical = 0n;
    const failed = [];
    for (const lib of libraries) {
      if (!host.isConnected) return;
      const row = el('div','space-row');
      usage.append(row);
      const title = openControl({library:lib,Path:'.'}, true);
      title.textContent = lib.name;
      const size = el('strong','', '…');
      const details = el('p','');
      const manage = el(api.manageURL ? 'a' : 'button','space-manage',t('保留设置'));
      if (api.manageURL) manage.href = api.manageURL(lib);
      else manage.onclick = () => api.manage(lib);
      row.append(title, size, details, manage);
      try {
        const report = await api.space(lib.id);
        if (!host.isConnected) return;
        const value = report.CommitId ? await api.size(lib.id,report.CommitId) : '0';
        bytes += BigInt(report.ContentBytes);
        logical += BigInt(value);
        size.textContent = formatBytes(report.ContentBytes);
        details.textContent = t('%s 个历史版本 · 可清理约 %s', report.Versions, formatBytes(report.Reclaimable));
      } catch {
        size.textContent = '—';
        failed.push(lib.name);
      }
    }
    total.textContent = formatBytes(bytes) + (failed.length ? ' · ' + t('部分统计') : '');
    current.textContent = t('当前文件大小（逻辑大小）') + ' · ' + formatBytes(logical);
    if (failed.length) summary.append(el('p','discover-error', t('未能读取：%s',failed.join('、'))));
    refresh();
  }
}
