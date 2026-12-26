import {fileFilters} from './file-filters.js';
import {formatBytes} from './byte-size.js';
import {setLocalTime} from './local-time.js';
import {t} from './i18n.js';
import {visibleItems} from './folder-sizes.js';
import {pageEnd} from './page-end.js';

function el(tag, cls, text = '') {
  const node = document.createElement(tag);
  node.className = cls;
  node.textContent = text;
  return node;
}

function button(label, action, cls = '') {
  const node = el('button', cls, t(label));
  node.type = 'button';
  node.onclick = action;
  return node;
}

function live(role, cls = 'discover-status') {
  const node = el('p', cls);
  node.setAttribute('role', role);
  return node;
}

const largestHome = {Mode:'largest', LibraryId:'', Query:'', Kind:'file', Since:'', PageSize:'20', PageToken:''};
const categories = [['video','视频'], ['image','图片'], ['document','文档'], ['audio','音频'], ['other','其他']];
const indexedKinds = [['image','图片'], ['document','文字文档'], ['pdf','PDF'],
  ['spreadsheet','表格'], ['presentation','演示文稿'], ['text','文本'], ['video','视频'],
  ['audio','音频'], ['archive','压缩包'], ['code','代码'], ['other','其他']];

class IndexingTimeout extends Error {}

async function readPage(load, signal, indexing) {
  for (let polls = 0; !signal.aborted; polls++) {
    const page = await load();
    if (signal.aborted) return;
    if (!page.Indexing || page.Expired) return page;
    if (polls === 60) throw new IndexingTimeout();
    indexing();
    await new Promise(resolve => {
      const timeout = setTimeout(done, Math.min(polls + 1, 5) * 1000);
      function done() {
        clearTimeout(timeout);
        signal.removeEventListener('abort', done);
        resolve();
      }
      signal.addEventListener('abort', done, {once:true});
    });
  }
}

let trashDialogId = 0;

export function discover(host, mode, api) {
  const photos = mode === 'photos', storage = mode === 'storage';
  const header = el('header', 'discover-head');
  header.append(el('h1', '', t({photos: '相册', search: '全局搜索', storage: '存储空间'}[mode])));
  const status = live('status');
  const problem = live('alert', 'discover-error');
  const results = el(photos ? 'div' : storage ? 'ol' : 'ul', photos ? 'album' : 'discover-list');
  if (!photos) results.setAttribute('role', 'list');
  const more = button('重试', refresh, 'discover-more');
  more.hidden = true;
  const query = el('input', 'discover-query');
  query.type = 'search';
  query.placeholder = t(photos ? '搜索照片名称' : '搜索所有资料库');
  query.setAttribute('aria-label', query.placeholder);
  const scope = el('select', 'discover-scope');
  scope.setAttribute('aria-label', t('资料库范围'));
  scope.add(new Option(t('所有资料库'), ''));
  const filters = !photos && !storage ? fileFilters(refresh, 'all', indexedKinds) : null;
  const kind = el('select', '');
  const libraryError = live('status', 'discover-error');
  const libraryRetry = button('重试', loadLibraries);
  libraryError.hidden = true;
  const thumbnails = photos ? visibleItems() : null;
  const selection = new Set();
  const actions = el('div', 'tools selection-actions space-selection');
  const selectionCount = live('status');
  const trash = button('移入回收站', confirmTrash, 'bare destructive');
  const notice = live('status', 'space-notice');
  const listHead = el('h2', '', t('大文件'));
  listHead.tabIndex = -1;
  const list = el('section', 'space-largest');
  let libraries, timer, request, continuation, writing = false;
  const overview = storage ? storageOverview(api, openControl, () => host.isConnected) : null;

  host.classList.add('discover');
  if (!storage) header.append(query, scope);
  if (photos) {
    host.replaceChildren(header, status, results, problem, more);
  } else if (storage) {
    kind.setAttribute('aria-label', t('文件类型'));
    kind.add(new Option(t('全部类型'), 'file'));
    for (const [value, label] of indexedKinds) kind.add(new Option(t(label), value));
    kind.onchange = refresh;
    const toolbar = el('div', 'space-toolbar');
    toolbar.append(listHead, scope, kind);
    actions.append(selectionCount, trash);
    list.append(toolbar, libraryError, notice, actions, status, problem, results, more);
    host.replaceChildren(header, overview.node, list);
    updateSelection();
  } else {
    host.replaceChildren(header, filters.controls, libraryError, status, problem, results, more);
    query.focus();
  }

  const lifetime = new MutationObserver(() => {
    if (host.isConnected) return;
    stopResults();
    thumbnails?.reset();
    overview?.stop();
    lifetime.disconnect();
  });
  lifetime.observe(host.parentNode, {childList:true});
  query.oninput = event => { if (!event.isComposing) refresh(); };
  query.oncompositionend = scope.onchange = refresh;
  void loadLibraries();
  if (!photos) refresh();

  async function loadLibraries() {
    libraryRetry.disabled = true;
    scope.disabled = true;
    if (photos) {
      more.hidden = true;
      status.textContent = t('正在加载照片…');
    }
    try {
      libraries = await api.libraries();
      if (!host.isConnected) return;
      for (const lib of libraries) scope.add(new Option(lib.name, lib.id));
      scope.disabled = false;
      libraryError.hidden = true;
      if (photos) refresh();
      else if (!writing) overview?.loadUsage(libraries);
    } catch {
      if (!host.isConnected) return;
      if (photos) {
        status.textContent = t('未能读取文件列表，请重试。');
        more.textContent = t('重试');
        more.onclick = loadLibraries;
        more.hidden = false;
      } else {
        libraryError.replaceChildren(t('未能读取资料库列表。'), ' ', libraryRetry);
        libraryError.hidden = false;
        overview?.usageUnavailable();
      }
    } finally {
      libraryRetry.disabled = false;
    }
  }

  function stopResults() {
    clearTimeout(timer);
    request?.abort();
    continuation?.remove();
    continuation = undefined;
  }

  function offerReload(message, label = '重试') {
    status.textContent = '';
    problem.textContent = t(message);
    more.textContent = t(label);
    more.onclick = refresh;
    more.hidden = false;
  }

  function refresh() {
    if (writing || (photos && !libraries)) return;
    stopResults();
    thumbnails?.reset();
    results.replaceChildren();
    results.removeAttribute('aria-busy');
    more.hidden = true;
    problem.textContent = '';
    request = new AbortController();
    const {signal} = request;
    const active = () => !signal.aborted && host.isConnected;
    const term = query.value.trim();
    if (photos) {
      status.textContent = t('正在加载照片…');
      timer = setTimeout(() => loadAlbum(term, scope.value, active, signal), term ? 250 : 0);
      return;
    }
    selection.clear();
    if (storage) updateSelection();
    const params = storage ? {...largestHome, LibraryId:scope.value, Kind:kind.value} : {
      Mode:'search', LibraryId:scope.value, Query:term, Kind:filters.type.value,
      Since:filters.since(), PageSize:'100', PageToken:'',
    };
    if (!storage && !term) {
      status.textContent = t('输入文件或文件夹名称。');
      return;
    }

    const home = storage && !params.LibraryId && params.Kind === largestHome.Kind;
    if (storage && !home) overview.ensureBreakdown();
    let shown = 0, expanded = !storage;
    status.textContent = t(storage ? '正在加载大文件…' : '正在查找…');
    results.setAttribute('aria-busy', 'true');
    timer = setTimeout(() => void load(''), term ? 250 : 0);

    async function load(cursor) {
      try {
        const indexing = () => { if (active()) status.textContent = t('正在整理文件…'); };
        const page = home && !cursor ? await overview.loadBreakdown() :
          await readPage(() => api.discover({...params, PageSize:cursor ? '100' : params.PageSize, PageToken:cursor}, signal), signal, indexing);
        if (!active()) return;
        if (page.Expired) {
          selection.clear();
          if (storage) {
            for (const check of results.querySelectorAll('input')) {
              check.checked = false;
              check.disabled = true;
            }
            updateSelection();
          }
          offerReload('文件列表已更新，请重新加载。', '重新加载');
          return;
        }
        results.append(...page.Items.map(hit => fileRow({
          ...hit, library: {id:hit.LibraryId, name:hit.LibraryName}, commit:hit.CommitId,
          Name:hit.Path.split('/').at(-1),
        }, ++shown)));
        status.textContent = shown ? t(storage ? '已显示 %s 个文件' : '%s 个匹配项', shown) :
          t(storage ? '没有符合条件的文件。' : '没有匹配的项目。请更换关键词或调整筛选条件。');
        if (!page.NextPageToken) return;
        const next = () => {
          continuation = pageEnd(() => load(page.NextPageToken), err => err.message);
          more.before(continuation);
          return continuation;
        };
        if (expanded) next();
        else {
          more.textContent = t('查看全部');
          more.onclick = () => {
            expanded = true;
            results.lastElementChild?.querySelector('.discover-open')?.focus({preventScroll:true});
            more.hidden = true;
            next().run();
          };
          more.hidden = false;
        }
      } catch (err) {
        if (!active()) return;
        const message = err instanceof IndexingTimeout ? '文件仍在整理中，请稍后重试。' : cursor ?
          '未能读取下一批，请重试。' : '未能读取文件列表，请重试。';
        if (cursor) throw new Error(t(message));
        offerReload(message);
      } finally {
        if (active() && !cursor) results.removeAttribute('aria-busy');
      }
    }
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

  function fileRow(file, rank) {
    const row = el('li', 'discover-row');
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
    if (storage) {
      const number = el('span', 'discover-rank', rank);
      number.setAttribute('aria-hidden', 'true');
      const label = el('label', 'discover-check');
      const check = el('input', '');
      check.type = 'checkbox';
      check.setAttribute('aria-label', t('选择 %s', path));
      check.onchange = () => {
        if (check.checked) selection.add(file);
        else selection.delete(file);
        updateSelection();
      };
      label.append(check);
      row.append(number, label);
    }
    row.append(info, el('span', '', folder ? t('文件夹') : formatBytes(file.Size)), modified);
    return row;
  }

  function loadAlbum(term, library, active, signal) {
    let shown = 0, month, grid;
    const message = err => err instanceof IndexingTimeout ? '照片仍在整理中，请稍后重试。' : '照片加载失败。';
    async function load(cursor) {
      const page = await readPage(() => api.photos(library, term, cursor, signal), signal, () => {
        if (active()) status.textContent = t('正在整理照片…');
      });
      if (!active()) return;
      if (page.Expired) {
        offerReload('相册已更新，请重新加载。', '重新加载');
        return;
      }
      for (const photo of page.Photos) {
        const date = new Date(photo.ModifiedAt);
        const key = date.getFullYear() * 12 + date.getMonth();
        if (key !== month) {
          month = key;
          const group = el('section', 'album-month');
          grid = el('div', 'album-grid');
          group.append(el('h2', '', date.toLocaleDateString(document.documentElement.lang, {year:'numeric', month:'long'})), grid);
          results.append(group);
        }
        insertPhoto(grid, {
          library: {id: photo.LibraryId, name: photo.LibraryName}, commit: photo.CommitId,
          Path: photo.Path, Name: photo.Path.split('/').at(-1), Type: 'File', ModifiedAt: photo.ModifiedAt,
        });
        shown++;
      }
      status.textContent = t('%s 张照片', shown);
      if (page.NextPageToken) {
        results.append(pageEnd(() => load(page.NextPageToken), err => t(message(err))));
      } else if (shown) {
        status.textContent += ' · ' + t('已显示全部照片');
      } else {
        status.textContent = t(term || library ? '还没有匹配的照片。' : '还没有照片。');
      }
    }
    void load('').catch(err => { if (active()) offerReload(message(err)); });
  }

  function insertPhoto(grid, file) {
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
    grid.append(link);
  }

  function updateSelection() {
    actions.hidden = !selection.size;
    status.hidden = selection.size > 0;
    selectionCount.textContent = t('已选择 %s 个条目', selection.size);
  }

  function confirmTrash() {
    if (writing || !selection.size) return;
    const batches = new Map();
    for (const file of selection) {
      const {id, name} = file.library;
      if (!batches.has(id)) batches.set(id, {id, name, commit:file.commit, paths:[]});
      const batch = batches.get(id);
      if (batch.commit !== file.commit) {
        notice.textContent = t('资料库已更新，请重新加载文件列表后再操作。');
        return;
      }
      batch.paths.push(file.Path);
      if (batch.paths.length > 1000) {
        notice.textContent = t('每个资料库一次最多移入 1,000 个文件，请减少选择。');
        return;
      }
    }
    const dialog = el('dialog', 'space-confirm');
    const title = el('h1', '', t('将 %s 个文件移入回收站？', selection.size));
    const warning = el('p', '', t('文件将移入回收站，删除会同步到其他设备。此操作不会立刻释放存储空间。'));
    const selected = el('ul', 'space-confirm-paths');
    selected.tabIndex = 0;
    for (const {name, paths} of batches.values()) {
      for (const path of paths) selected.append(el('li', '', `${name} / ${path}`));
    }
    const buttons = el('div', 'space-confirm-actions');
    const cancel = button('取消', () => dialog.close());
    cancel.autofocus = true;
    const confirm = button('移入回收站', () => {
      dialog.close();
      void moveToTrash([...batches.values()], selection.size);
    }, 'destructive');
    confirm.setAttribute('aria-describedby', warning.id = `discover-trash-warning-${++trashDialogId}`);
    dialog.setAttribute('aria-labelledby', title.id = `discover-trash-title-${trashDialogId}`);
    dialog.setAttribute('aria-describedby', warning.id);
    dialog.addEventListener('close', () => dialog.remove(), {once:true});
    buttons.append(cancel, confirm);
    dialog.append(title, warning, selected, buttons);
    host.append(dialog);
    dialog.showModal();
  }

  async function moveToTrash(batches, count) {
    if (writing) return;
    writing = true;
    stopResults();
    results.removeAttribute('aria-busy');
    status.textContent = '';
    more.hidden = true;
    listHead.focus({preventScroll:true});
    for (const node of [scope, kind, actions, results]) node.inert = true;
    notice.textContent = t('正在移入回收站…');
    let completed = 0, failure;
    for (const {id, name, commit, paths} of batches) {
      try {
        if (await api.trashFiles(id, commit, paths) === 'stale') {
          failure = t('「%s」已更新，未移入回收站。', name);
          break;
        }
        completed += paths.length;
      } catch {
        failure = t('无法确认「%s」中的操作结果。请先核对文件列表和回收站。', name);
        break;
      }
    }
    if (!host.isConnected) return;
    writing = false;
    for (const node of [scope, kind, actions, results]) node.inert = false;
    notice.textContent = failure ? t('已确认移入回收站：%s / %s。%s', completed, count, failure) :
      t('已将 %s 个文件移入回收站。', completed);
    overview.stop();
    if (libraries) overview.loadUsage(libraries);
    refresh();
  }
}

function storageOverview(api, openControl, active) {
  const node = el('div', 'space-summary');
  const usage = el('section', 'space-card');
  const breakdown = el('section', 'space-card');
  const chart = el('div', 'space-chart');
  const chartStatus = live('status');
  const used = el('strong', 'space-total');
  const usageStatus = live('status');
  const usageRetry = button('重试', () => loadUsage(lastLibraries));
  const chartRetry = button('重试', () => { void loadBreakdown().catch(() => {}); });
  chartRetry.hidden = usageRetry.hidden = true;
  const details = el('details', 'space-details');
  const rows = el('div', 'space-usage');
  details.append(el('summary', '', t('各资料库用量与保留设置')), rows,
    el('p', 'space-hint', t('可清理量按历史版本保留 1 天估算，已排除仍在使用的内容块。这里只预览，不会删除文件。')));
  details.hidden = true;
  breakdown.append(el('h2', '', t('当前文件大小')), el('p', 'space-scope', t('所有资料库 · 逻辑大小')), chartStatus, chartRetry, chart);
  usage.append(el('h2', '', t('已用内容空间')), el('p', 'space-scope', t('含历史版本和回收站')), used,
    el('p', 'space-hint', t('同一资料库内，重复的内容块只计一次。')),
    usageStatus, usageRetry);
  node.append(breakdown, usage, details);
  usageStatus.textContent = t('统计中…');
  used.setAttribute('aria-busy', 'true');
  let lastLibraries, usageVersion = 0, chartRequest, chartPending, hasBreakdown = false;

  function loadBreakdown() {
    if (chartPending) return chartPending;
    const controller = chartRequest = new AbortController();
    const {signal} = controller;
    chartStatus.textContent = t('统计中…');
    chartRetry.hidden = true;
    chart.setAttribute('aria-busy', 'true');
    chartPending = readPage(() => api.discover(largestHome, signal), signal, () => {
      chartStatus.textContent = t('正在整理文件…');
    }).then(page => {
      if (signal.aborted || !active()) return;
      if (!page.Expired && page.Categories) {
        renderBreakdown(chart, page.Categories);
        hasBreakdown = true;
        chartStatus.textContent = '';
      } else {
        chartError();
      }
      return page;
    }).catch(err => {
      if (!signal.aborted && active()) chartError();
      throw err;
    }).finally(() => {
      if (controller !== chartRequest) return;
      chart.removeAttribute('aria-busy');
      chartPending = undefined;
    });
    return chartPending;
  }

  function chartError() {
    hasBreakdown = false;
    chart.replaceChildren();
    chartStatus.textContent = t('未能读取分类统计。');
    chartRetry.hidden = false;
  }

  function usageUnavailable() {
    used.removeAttribute('aria-busy');
    usageStatus.textContent = t('资料库列表可用后将显示已用空间。');
  }

  async function loadUsage(libraries) {
    lastLibraries = libraries;
    const version = ++usageVersion;
    const current = () => version === usageVersion && active();
    used.setAttribute('aria-busy', 'true');
    used.textContent = '';
    usageStatus.textContent = t('统计中…');
    usageRetry.hidden = true;
    details.hidden = !libraries.length;
    rows.replaceChildren();
    let bytes = 0n;
    const failed = [];
    for (const lib of libraries) {
      const row = el('div', 'space-row');
      const title = openControl({library:lib, Path:'.'}, true);
      title.textContent = lib.name;
      const size = el('strong', '', '…');
      const info = el('p', '');
      const manage = api.manageURL ? el('a', 'space-manage', t('保留设置')) :
        button('保留设置', () => api.manage(lib), 'space-manage');
      if (api.manageURL) manage.href = api.manageURL(lib);
      row.append(title, size, info, manage);
      rows.append(row);
      try {
        const report = await api.space(lib.id);
        if (!current()) return;
        bytes += BigInt(report.ContentBytes);
        size.textContent = formatBytes(report.ContentBytes);
        info.textContent = t('%s 个历史版本 · 可清理约 %s', report.Versions, formatBytes(report.Reclaimable));
      } catch {
        if (!current()) return;
        size.textContent = '—';
        failed.push(lib.name);
      }
    }
    const partial = failed.length > 0 && failed.length < libraries.length;
    used.textContent = failed.length && !partial ? '—' : formatBytes(bytes);
    usageStatus.textContent = !libraries.length ? t('还没有资料库。') : failed.length ?
      t(partial ? '部分统计 · 未能读取：%s' : '未能读取：%s', failed.join('、')) : '';
    usageRetry.hidden = !failed.length;
    used.removeAttribute('aria-busy');
  }

  return {node, loadBreakdown, loadUsage, usageUnavailable,
    ensureBreakdown() { if (!hasBreakdown) void loadBreakdown().catch(() => {}); },
    stop() {
      usageVersion++;
      chartRequest?.abort();
      chartRequest = chartPending = undefined;
      hasBreakdown = false;
      chart.replaceChildren();
    },
  };
}

function renderBreakdown(chart, values) {
  const sizes = categories.map(([key]) => BigInt(values[key]));
  const total = sizes.reduce((sum, value) => sum + value, 0n);
  const svg = tag => document.createElementNS('http://www.w3.org/2000/svg', tag);
  const bar = svg('svg');
  bar.classList.add('space-bar');
  bar.setAttribute('viewBox', '0 0 1000 10');
  bar.setAttribute('preserveAspectRatio', 'none');
  bar.setAttribute('aria-hidden', 'true');
  const legend = el('ul', 'space-legend');
  legend.setAttribute('role', 'list');
  const position = value => total ? Number(value * 1000000n / total) / 1000 : 0;
  let offset = 0n;
  categories.forEach(([key, label], i) => {
    const size = sizes[i];
    const item = el('li', '');
    item.dataset.category = key;
    item.append(el('span', '', t(label)), el('strong', '', formatBytes(size)));
    legend.append(item);
    if (size) {
      const part = svg('rect');
      part.dataset.category = key;
      const start = position(offset);
      offset += size;
      part.setAttribute('x', start);
      part.setAttribute('width', position(offset) - start);
      part.setAttribute('height', '10');
      bar.append(part);
    }
  });
  chart.replaceChildren(el('strong', 'space-total', formatBytes(total)), bar, legend);
}
