import {t} from './i18n.js';
import {setByteSize} from './byte-size.js';
import {fileIcon} from './file-icon.js';
import {visibleFolderSizes} from './folder-sizes.js';
import {searchPages} from './file-search.js';
import {fileFilters} from './file-filters.js';
import {bindFileSort} from './file-sort.js';
import {setLocalTime} from './local-time.js';
import {bindUploads} from './uploads.js';
import {bindFileActions} from './file-actions.js';
import {customizeFolder, paintFolder} from './file-tools.js';

const directoryPath = location.pathname;
const page = new URLSearchParams(location.search);
const workspace = document.querySelector('.file-workspace');
const browse = document.querySelector('#browse-list');
const status = document.querySelector('#directory-status');
const retry = document.querySelector('#directory-retry');
const footer = browse.querySelector('.list-footer');
const search = document.querySelector('#file-search');
const folderSizes = visibleFolderSizes();
const table = browse.querySelector('.files');
const requestedOrder = page.get('sort');
let order = /^-?(name|size|modified)$/.test(requestedOrder) ? requestedOrder : 'name';
let directoryRequest = new AbortController();
let directoryCommit = page.get('commit');
const currentPath = page.get('path') ?? '.';
const api = workspace.dataset.api.replace(/\/files$/, '');
let toolbarReady = false;
const favorites = new Set(), styles = new Map();
let loadedMarks = readMarks();
async function readMarks() {
  try {
    const response = await fetch(`${api}/marks`, {redirect: 'error'});
    if (!response.ok) return;
    const {Marks} = await response.json();
    favorites.clear();
    styles.clear();
    for (const mark of Marks) {
      if (mark.Favorite) favorites.add(mark.Path);
      if (mark.Appearance) styles.set(mark.Path, mark.Appearance);
    }
  } catch { /* Listing files does not require personal marks. */ }
}
function saveMark(path, favorite) {
  return fetch(`${api}/marks`, {method: 'POST', redirect: 'error', keepalive: true,
    headers: {'Content-Type': 'application/json'}, body: JSON.stringify({Path: path, Favorite: favorite})});
}
const uploads = bindUploads(`${api}/uploads`, currentPath, () => reloadDirectory(null));
bindFileSort(table.tHead, order, next => {
  order = next;
  for (const link of document.querySelectorAll('#directory-path a[data-path]')) link.href = directoryLink(link.dataset.path);
  reloadDirectory(directoryCommit);
});

const actions = bindFileActions({
  api, folder: currentPath, pinned: page.has('commit'),
  refresh() {
    if (browse.hidden) document.querySelector('#clear-search').click();
    loadedMarks = readMarks();
    reloadDirectory(null);
  },
  readFolders: (id, path, offset, signal) => readDirectory(`${directoryURL(id, path, offset)}&FoldersOnly=1`, signal),
});

function reloadDirectory(commit) {
  actions.reset();
  table.hidden = true;
  directoryCommit = commit;
  directoryRequest.abort();
  directoryRequest = new AbortController();
  folderSizes.reset();
  if (!document.querySelector('#version-sidebar').hidden) {
    document.querySelector('#close-versions').click();
    table.tHead.querySelector('[aria-sort] button').focus({preventScroll: true});
  }
  table.tBodies[0].replaceChildren();
  document.querySelector('#directory-count').hidden = true;
  const url = new URL(location.href);
  if (order !== 'name' || url.searchParams.has('sort')) url.searchParams.set('sort', order);
  url.searchParams.delete('offset');
  history.replaceState(null, '', url);
  document.querySelector('#unpublished').hidden = true;
  document.querySelector('#empty-directory').hidden = true;
  loadDirectory(directoryURL(directoryCommit, currentPath, 0, order));
}
let nextPage;
const observer = new IntersectionObserver(entries => {
  if (entries.some(entry => entry.isIntersecting) && nextPage && !browse.hidden) loadDirectory(nextPage);
}, {rootMargin: '0px 0px 320px'});
workspace.hidden = false;
search.closest('label').hidden = false;
enableSearch();
loadDirectory(directoryURL(directoryCommit, currentPath, page.get('offset'), order));

function directoryLink(path) {
  const query = new URLSearchParams({path});
  if (page.has('commit')) query.set('commit', page.get('commit'));
  if (order !== 'name') query.set('sort', order);
  return `${directoryPath}?${query}`;
}

function enableDirectoryToolbar(path, parent) {
  if (!page.has('commit')) {
    document.querySelector('#collect-here').href = `${directoryPath}/link?${new URLSearchParams({path, collect: '1'})}`;
    document.querySelector('#directory-tools').hidden = false;
    uploads.enable();
  }
  const nav = document.querySelector('#directory-path');
  const trail = document.querySelector('#directory-trail');
  const title = document.querySelector('#directory-title');
  const ancestors = document.querySelector('#directory-ancestors');
  const menu = ancestors.querySelector('.action-list');
  if (path !== '.') {
    const parentLink = document.querySelector('#directory-parent');
    parentLink.dataset.path = parent;
    parentLink.dataset.dropPath = parent;
    parentLink.href = directoryLink(parent);
    parentLink.hidden = false;
    const parts = path.split('/');
    const library = title.textContent;
    title.textContent = parts.pop();
    for (const [index, name] of [library, ...parts].entries()) {
      const link = document.createElement('a');
      link.textContent = name;
      link.dir = 'auto';
      link.dataset.path = parts.slice(0, index).join('/') || '.';
      link.dataset.dropPath = link.dataset.path;
      link.href = directoryLink(link.dataset.path);
      trail.append(link);
    }
  }
  title.title = title.textContent;
  // Use the same links in the compact menu, nearest parent first.
  const links = [...trail.children];
  const nearestFirst = [...links].reverse();
  new ResizeObserver(() => {
    if (!nav.clientWidth) return;
    if (trail.hidden) {
      ancestors.hidden = true;
      trail.hidden = false;
      trail.replaceChildren(...links);
    }
    if (nav.scrollWidth > nav.clientWidth || title.scrollWidth > title.clientWidth) {
      menu.replaceChildren(...nearestFirst);
      trail.hidden = true;
      ancestors.hidden = false;
    } else ancestors.open = false;
  }).observe(nav);
}

function directoryURL(commit, path, offset, sort = 'name') {
  const query = new URLSearchParams({Path: path});
  if (commit) query.set('CommitId', commit);
  if (offset) query.set('Offset', offset);
  if (sort !== 'name') query.set('Sort', sort);
  return `${workspace.dataset.api}?${query}`;
}

async function readDirectory(url, signal) {
  const response = await fetch(url, {signal, redirect: 'error', headers: {'Filecloud-Directory-Sizes': 'deferred'}});
  if (response.status === 401) location.replace('/login');
  if (!response.ok) {
    const messages = {400: '目录或分页参数无效。', 404: '找不到该资料库、版本或目录。', 429: '目录读取繁忙，请稍后重试。'};
    throw new Error(t(messages[response.status] || '暂时无法读取文件列表。'));
  }
  return (await response.json()).Directory;
}

async function loadDirectory(url) {
  nextPage = null;
  observer.disconnect();
  retry.hidden = true;
  retry.onclick = () => loadDirectory(url);
  status.textContent = t('正在读取目录项…');
  const {signal} = directoryRequest;
  try {
    const {CommitId, Path, Parent, Entries, NextOffset, Total} = await readDirectory(url, signal);
    if (signal.aborted) return;
    directoryCommit = CommitId;
    actions.display(CommitId, Total);
    if (!toolbarReady) {
      enableDirectoryToolbar(Path, Parent);
      toolbarReady = true;
    }
    status.textContent = '';
    if (!CommitId) { document.querySelector('#unpublished').hidden = false; return; }
    if (!Entries.length) { document.querySelector('#empty-directory').hidden = false; return; }
    for (const entry of Entries) {
      const path = Path === '.' ? entry.Name : `${Path}/${entry.Name}`;
      appendEntry(table, CommitId, path, entry);
    }
    document.querySelector('#visible-count').textContent = table.tBodies[0].rows.length;
    document.querySelector('#directory-count').hidden = table.hidden = false;
    if (NextOffset) {
      nextPage = directoryURL(CommitId, Path, NextOffset, order);
      if (!browse.hidden) observer.observe(footer);
    } else status.textContent = t('已到目录末尾');
  } catch (error) {
    if (signal.aborted) return;
    status.textContent = directoryError(error);
    retry.hidden = false;
  }
}

function directoryError(error) {
  if (error instanceof TypeError || error instanceof SyntaxError) return t('未能读取文件列表，请重试。');
  return t(error.message);
}

function enableSearch() {
  const results = document.querySelector('#search-list');
  const table = results.querySelector('.files');
  const message = document.querySelector('#search-status');
  const more = document.querySelector('#search-more');
  const clear = document.querySelector('#clear-search');
  const filters = fileFilters(() => update(true));
  document.querySelector('#search-filters').append(filters.controls);
  let query = '', request, timer, browseScroll;
  const searchEnd = new IntersectionObserver(entries => {
    if (entries.some(entry => entry.isIntersecting) && !more.hidden && !more.disabled) more.click();
  });

  clear.onclick = () => { search.value = ''; update(); search.focus({preventScroll: true}); };
  search.addEventListener('keydown', event => {
    if (!event.isComposing && event.key === 'Escape' && search.value) {
      event.preventDefault();
      clear.click();
    }
  });
  search.addEventListener('input', event => { if (!event.isComposing) update(); });
  search.addEventListener('compositionend', update);
  window.addEventListener('pagehide', () => { clearTimeout(timer); request?.abort(); });

  function update(force = false) {
    const term = search.value.trim();
    if (query === term && force !== true) return;
    if (!query) browseScroll = window.scrollY;
    query = term;
    request?.abort();
    clearTimeout(timer);
    searchEnd.disconnect();
    observer.disconnect();
    if (!document.querySelector('#version-sidebar').hidden) {
      document.querySelector('#close-versions').click();
      search.focus({preventScroll: true});
    }
    browse.hidden = document.querySelector('#directory-heading').hidden = !!term;
    results.hidden = document.querySelector('#search-heading').hidden = !term;
    table.tBodies[0].replaceChildren();
    more.hidden = table.hidden = true;
    if (!term) {
      filters.reset();
      window.scrollTo(0, browseScroll);
      if (nextPage) observer.observe(footer);
      return;
    }
    window.scrollTo(0, 0);
    request = new AbortController();
    const {signal} = request;
    // A sparse match must not trigger an unbounded crawl after a single keystroke.
    const next = searchPages((head, path, offset) => readDirectory(directoryURL(head, path, offset), signal), term, 8, filters.type.value, filters.since());
    message.textContent = t('正在搜索此资料库…');
    timer = setTimeout(load, 250);
    more.onclick = load;

    async function load() {
      searchEnd.disconnect();
      more.disabled = true;
      message.textContent = t('正在搜索此资料库…');
      try {
        const page = await next(() => !signal.aborted);
        if (!page || signal.aborted) return;
        for (const entry of page.hits) appendEntry(table, page.commit, entry.Path, entry, true);
        const count = table.tBodies[0].rows.length;
        table.hidden = !count;
        if (page.more) message.textContent = t('已找到 %s 个匹配项，仍有目录未搜索。', count);
        else if (count) message.textContent = t('搜索完成，共 %s 个匹配项。', count);
        else message.textContent = t('没有匹配的项目。请更换关键词或调整筛选条件。');
        more.textContent = t('继续搜索');
        more.hidden = !page.more;
        // Scroll for more on long lists. A short or sparse list waits for the button.
        if (page.more && page.hits.length && more.getBoundingClientRect().top >= window.innerHeight)
          searchEnd.observe(more);
      } catch (error) {
        if (signal.aborted) return;
        message.textContent = directoryError(error);
        more.textContent = t('重试');
        more.hidden = false;
      } finally {
        if (!signal.aborted) more.disabled = false;
      }
    }
  }
}

function appendEntry(table, commit, path, entry, showPath = false) {
  const folder = entry.Type === 'Directory';
  const row = document.querySelector(folder ? '#folder-row' : '#file-row').content.cloneNode(true);
  row.querySelector('.entry-name').textContent = entry.Name;
  if (showPath) {
    const detail = row.querySelector('.entry-path');
    detail.hidden = false;
    detail.textContent = path.includes('/') ? path : t('根目录');
  }
  const cell = row.querySelector('.entry-size');
  if (entry.Size !== '') setByteSize(cell, entry.Size);
  else {
    cell.textContent = t('统计中…');
    folderSizes.watch(cell.closest('tr'), async () => {
      const query = new URLSearchParams({CommitId: commit, Path: path});
      const response = await fetch(`${workspace.dataset.api.replace(/\/files$/, '/size')}?${query}`, {redirect: 'error'});
      if (!response.ok) throw new Error();
      return (await response.json()).Size;
    }, size => {
      if (size !== undefined) setByteSize(cell, size);
      else cell.textContent = t('大小暂不可用');
    });
  }
  const query = '?' + new URLSearchParams({commit, path});
  row.querySelector('.entry-link').href = folder ? directoryLink(path) : `${directoryPath}/file-preview${query}`;
  row.querySelector('.entry-link').addEventListener('click', event => {
    if (!(event.ctrlKey || event.metaKey || event.shiftKey)) void saveMark(path).catch(() => {});
  });
  row.querySelector('.share-file').href = `${directoryPath}/link${query}`;
  if (folder) {
    const collect = row.querySelector('.collect-files');
    collect.href = `${directoryPath}/link${query}&collect=1`;
    collect.hidden = page.has('commit');
  }
  const star = row.querySelector('.favorite-file');
  const menu = star.closest('details');
  const toggle = menu.querySelector('summary');
  const inspector = row.querySelector('.show-info');
  inspector.dataset.path = path;
  inspector.dataset.commit = commit;
  if (folder) {
    const customize = row.querySelector('.customize-folder');
    const icon = row.querySelector('.entry-link .icon');
    customize.hidden = page.has('commit');
    customize.dataset.path = path;
    const paint = () => paintFolder(icon, styles.get(path));
    customize.addEventListener('appearance-changed', paint);
    loadedMarks.then(() => { if (styles.has(path)) paint(); });
    customize.onclick = async () => {
      menu.open = false;
      toggle.focus({preventScroll:true});
      await loadedMarks;
      customizeFolder(entry.Name, styles.get(path), async value => {
        const res = await fetch(`${api}/marks`, {method:'POST',redirect:'error',headers:{'Content-Type':'application/json'},
          body:JSON.stringify({Path:path,CommitId:commit,Appearance:value})});
        if (!res.ok) throw new Error();
        styles.set(path,value);
        for (const other of workspace.querySelectorAll('.customize-folder')) {
          if (other.dataset.path === path) other.dispatchEvent(new Event('appearance-changed'));
        }
      });
    };
  } else {
    const link = row.querySelector('.open-preview');
    link.title = t('空格键快速预览');
    link.setAttribute('aria-keyshortcuts','Space');
    link.onkeydown = event => {
      if (event.key === ' ' && !event.repeat) { event.preventDefault(); link.click(); }
    };
  }
  const indicator = star.querySelector('svg').cloneNode(true);
  indicator.classList.add('favorite-indicator');
  indicator.setAttribute('aria-hidden', 'true');
  star.dataset.path = path;
  function paintStar() {
    const saved = favorites.has(path);
    star.querySelector('span').textContent = t(saved ? '取消收藏' : '收藏');
    star.setAttribute('aria-pressed', String(saved));
    if (saved) menu.before(indicator);
    else indicator.remove();
  }
  star.addEventListener('favorite-changed', paintStar);
  loadedMarks.then(paintStar);
  star.onclick = async () => {
    star.disabled = true;
    try {
      await loadedMarks;
      const add = !favorites.has(path);
      if (!(await saveMark(path, add)).ok) throw new Error();
      if (add) favorites.add(path); else favorites.delete(path);
      for (const other of workspace.querySelectorAll('.favorite-file')) {
        if (other.dataset.path === path) other.dispatchEvent(new Event('favorite-changed'));
      }
      document.querySelector('#feedback').textContent = t(add ? '已收藏' : '已取消收藏');
    } catch {
      const message = document.querySelector('#file-message');
      message.textContent = t('无法保存收藏，请重试。');
      message.hidden = false;
      message.scrollIntoView({block: 'nearest'});
    } finally {
      star.disabled = false;
      menu.open = false;
      toggle.focus({preventScroll: true});
    }
  };
  const label = showPath ? path : entry.Name;
  row.querySelector('summary').setAttribute('aria-label', t('%s 的更多操作', label));
  actions.bindRow(row, commit, path, entry, showPath);
  if (!folder) {
    row.querySelector('.download-file').href = `${directoryPath}/file-preview${query}&mode=download`;
    row.querySelector('.entry-link use').setAttribute('href', `#i-${fileIcon(entry.Name)}`);
    const versions = row.querySelector('.open-versions');
    versions.href = `${directoryPath}/file-history${query}`;
    versions.setAttribute('aria-label', t('查看 %s 的历史版本', label));
  }
  setLocalTime(row.querySelector('time'), entry.ModifiedAt);
  table.tBodies[0].append(row);
}
