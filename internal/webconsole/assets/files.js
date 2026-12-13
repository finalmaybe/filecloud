import {t} from './i18n.js';
import {setByteSize} from './byte-size.js';
import {fileIcon} from './file-icon.js';
import {visibleFolderSizes} from './folder-sizes.js';
import {searchPages} from './file-search.js';
import {bindFileSort} from './file-sort.js';
import {setLocalTime} from './local-time.js';
import {bindUploads} from './uploads.js';

const directoryPath = location.pathname;
const page = new URLSearchParams(location.search);
const workspace = document.querySelector('.file-workspace');
const browse = document.querySelector('#browse-list');
const status = document.querySelector('#directory-status');
const retry = document.querySelector('#directory-retry');
const footer = browse.querySelector('.list-footer');
const search = document.querySelector('#file-search');
const deleteDialog = document.querySelector('#delete-dialog');
deleteDialog.querySelector('button[type="button"]').addEventListener('click', () => deleteDialog.close());
const folderSizes = visibleFolderSizes();
const table = browse.querySelector('.files');
const requestedOrder = page.get('sort');
let order = /^-?(name|size|modified)$/.test(requestedOrder) ? requestedOrder : 'name';
let directoryRequest = new AbortController();
let directoryCommit = page.get('commit');
const currentPath = page.get('path') ?? '.';
const uploads = bindUploads(workspace.dataset.api.replace(/\/files$/, '/uploads'), currentPath, () => reloadDirectory(null));
bindFileSort(table.tHead, order, next => {
  order = next;
  reloadDirectory(directoryCommit);
});

function reloadDirectory(commit) {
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
    const {CommitId, Path, Parent, Entries, NextOffset} = await readDirectory(url, signal);
    if (signal.aborted) return;
    directoryCommit = CommitId;
    if (!page.has('commit')) uploads.enable();
    status.textContent = '';
    if (!CommitId) { document.querySelector('#unpublished').hidden = false; return; }
    if (Path !== '.') {
      const root = document.querySelector('#directory-root');
      const parent = document.querySelector('#directory-parent');
      root.href = directoryLink('.');
      parent.href = directoryLink(Parent);
      root.hidden = parent.hidden = document.querySelector('#path-separator').hidden = false;
      document.querySelector('#directory-title').textContent = Path;
    }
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

  function update() {
    const term = search.value.trim();
    if (query === term) return;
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
      window.scrollTo(0, browseScroll);
      if (nextPage) observer.observe(footer);
      return;
    }
    window.scrollTo(0, 0);
    request = new AbortController();
    const {signal} = request;
    // A sparse match must not trigger an unbounded crawl after a single keystroke.
    const next = searchPages((head, path, offset) => readDirectory(directoryURL(head, path, offset), signal), term, 8);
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
        if (page.more) message.textContent = t('已找到 %s 个匹配文件，还有目录项未搜索。', count);
        else if (count) message.textContent = t('搜索完成，共 %s 个匹配文件。', count);
        else message.textContent = t('没有匹配的文件。试试文件名中的其他文字。');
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
    detail.textContent = path;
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
  const label = showPath ? path : entry.Name;
  row.querySelector('summary').setAttribute('aria-label', t('%s 的更多操作', label));
  row.querySelector('.move-trash').addEventListener('click', event => {
    const form = deleteDialog.querySelector('form');
    form.elements.namedItem('path').value = path;
    form.elements.namedItem('commit').value = commit;
    deleteDialog.querySelector('#delete-target').textContent = path;
    deleteDialog.querySelector('#delete-effect span').textContent = t(folder ? '整个目录将作为一条记录移入回收站。' : '文件将移入回收站。');
    const menu = event.currentTarget.closest('details');
    menu.open = false;
    menu.querySelector('summary').focus({preventScroll: true});
    deleteDialog.showModal();
  });
  if (!folder) {
    row.querySelector('.entry-link use').setAttribute('href', `#i-${fileIcon(entry.Name)}`);
    const versions = row.querySelector('.open-versions');
    versions.href = `${directoryPath}/file-history${query}`;
    versions.setAttribute('aria-label', t('查看 %s 的历史版本', label));
  }
  setLocalTime(row.querySelector('time'), entry.ModifiedAt);
  table.tBodies[0].append(row);
}
