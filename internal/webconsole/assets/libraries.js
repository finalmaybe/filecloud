import {t} from './i18n.js';
import {setByteSize} from './byte-size.js';
import {setLocalTime} from './local-time.js';
import {pageEnd} from './page-end.js';

const table = document.querySelector('.libraries');
const info = document.querySelector('#info-dialog');
const dialog = document.querySelector('#library-dialog');
const opener = document.querySelector('#create-library');
const form = dialog.querySelector('form');
const submit = form.querySelector('[type="submit"]');
const error = document.querySelector('#create-error');
const createID = crypto.randomUUID();
const manage = document.querySelector('#manage-dialog');
const rename = document.querySelector('#rename-library');
const remove = document.querySelector('#delete-library');
const manageError = manage.querySelector('[role="alert"]');
const showDelete = document.querySelector('#show-library-delete');
const manageTitle = document.querySelector('#manage-title');
const renameTitle = manageTitle.textContent;
const deleteName = document.querySelector('#delete-library-name');
manage.oninput = updateActions;
function updateActions() {
  if (manage.hasAttribute('aria-busy')) return;
  const name = rename.elements.namedItem('name').value.trim();
  rename.querySelector('[type=submit]').disabled = !name || name === rename.elements.original.value;
  remove.querySelector('[type=submit]').disabled = remove.elements.confirm.value !== deleteName.textContent;
}
remove.elements.confirm.onkeydown = event => {
  if (event.key === 'Enter' && !event.isComposing) event.preventDefault();
};
for (const cancel of manage.querySelectorAll('[data-cancel]')) cancel.onclick = () => manage.close();
manage.oncancel = event => { if (manage.hasAttribute('aria-busy')) event.preventDefault(); };

let sizeQueue = Promise.resolve();
loadLibraries(new URLSearchParams(location.search).get('cursor')).catch(err => {
  document.querySelector('#list-status').textContent = err.message;
  document.querySelector('#list-retry').hidden = false;
});
opener.disabled = false;
if (!('commandForElement' in opener)) {
  opener.addEventListener('click', () => dialog.showModal());
  document.querySelector('#cancel-create').addEventListener('click', () => dialog.close());
}
dialog.addEventListener('close', () => opener.focus());
info.querySelector('.info-heading button').addEventListener('click', () => info.close());

form.addEventListener('submit', async event => {
  event.preventDefault();
  if (submit.disabled) return;
  submit.disabled = true;
  submit.textContent = t('正在创建…');
  error.hidden = true;
  try {
    const request = {Name: form.elements.name.value};
    if (form.elements.trashDays.value) request.TrashDays = form.elements.trashDays.valueAsNumber;
    if (form.elements.historyDays.value) request.HistoryDays = form.elements.historyDays.valueAsNumber;
    const {Library} = await libraryRequest(`/v1/libraries/${createID}`, {
      method: 'PUT', headers: {'Content-Type': 'application/json'},
      body: JSON.stringify(request),
    });
    location.assign(`/libraries/${Library.LibraryId}`);
  } catch (err) {
    error.textContent = err.message;
    error.hidden = false;
    submit.disabled = false;
    submit.textContent = t('确定创建');
  }
});

async function loadLibraries(cursor) {
  const params = new URLSearchParams({PageSize: '50'});
  if (cursor) params.set('PageToken', cursor);
  const {Libraries, NextPageToken} = await libraryRequest(`/v1/libraries?${params}`);
  const cells = Libraries.map(appendLibrary).filter(cell => cell.dataset.sizeUrl);
  refreshList();
  document.querySelector('#list-status').hidden = true;
  if (NextPageToken) document.querySelector('#list-end').append(pageEnd(() => loadLibraries(NextPageToken)));

  // Size reads share the owner's traversal slot, including across pages.
  sizeQueue = sizeQueue.then(async () => {
    for (const cell of cells) {
      try {
        const {Size} = await libraryRequest(cell.dataset.sizeUrl);
        setByteSize(cell, Size);
      } catch {
        cell.textContent = t('未知');
        cell.title = t('未能读取该版本的大小，可刷新列表重试');
      }
    }
  });
}

function refreshList() {
  const empty = !table.tBodies[0].rows.length;
  table.hidden = empty;
  document.querySelector('#empty-libraries').hidden = !empty;
  document.querySelector('.list-footer').hidden = empty;
  const filter = document.querySelector('#list-filter');
  filter.closest('label').hidden = empty;
  if (empty) {
    filter.value = '';
    document.querySelector('#filter-empty').hidden = true;
    document.querySelector('#list-end').hidden = false;
  } else {
    filter.dispatchEvent(new Event('input'));
  }
}

function appendLibrary(library) {
  const row = document.querySelector('#library-row').content.firstElementChild.cloneNode(true);
  row.querySelector('.entry-link').href = `/libraries/${library.LibraryId}`;
  const toggle = row.querySelector('summary');
  function setName(name) {
    library.Name = name;
    row.querySelector('.entry-name').textContent = name;
    toggle.setAttribute('aria-label', t('%s 的更多操作', name));
  }
  setName(library.Name);
  row.querySelector('.manage-library').onclick = () => {
    row.querySelector('details').open = false;
    toggle.focus({preventScroll: true});
    manageLibrary(library, row, setName);
  };
  const size = row.querySelector('.entry-size');
  if (library.HeadCommitId) {
    size.dataset.sizeUrl = `/v1/libraries/${library.LibraryId}/size?` + new URLSearchParams({CommitId: library.HeadCommitId});
  } else {
    setByteSize(size, '0');
  }
  setLocalTime(row.querySelector('time'), library.CreatedAt);
  row.querySelector('[aria-controls="info-dialog"]').addEventListener('click', () => {
    info.querySelector('#info-name').textContent = library.Name;
    setLocalTime(info.querySelector('#info-created'), library.CreatedAt);
    info.querySelector('#library-id').textContent = library.LibraryId;
    info.querySelector('[data-copy-status]').textContent = '';
    const head = info.querySelector('#head-id');
    head.textContent = library.HeadCommitId || '';
    head.closest('dd').hidden = info.querySelector('#head-label').hidden = !library.HeadCommitId;
    row.querySelector('details').open = false;
    toggle.focus({preventScroll: true});
    info.showModal();
  });
  table.tBodies[0].append(row);
  return size;
}

function manageLibrary(library, row, setName) {
  const name = rename.elements.namedItem('name');
  const endpoint = `/libraries/${library.LibraryId}/manage`;
  manageTitle.textContent = renameTitle;
  rename.hidden = false;
  remove.hidden = manageError.hidden = true;
  name.value = rename.elements.original.value = library.Name;
  remove.reset();
  updateActions();
  manage.showModal();
  name.select();

  showDelete.onclick = () => busy(showDelete, t('正在读取…'), async () => {
    const {Library} = await libraryRequest(`/v1/libraries/${library.LibraryId}`);
    remove.elements.version.value = /^"head-version-(\d+)"$/.exec(Library.ETag)[1];
    deleteName.textContent = Library.Name;
    manageTitle.textContent = manageTitle.dataset.delete;
    rename.hidden = true;
    remove.hidden = false;
    remove.elements.confirm.focus();
  });
  manage.onsubmit = event => {
    event.preventDefault();
    const deleting = event.target === remove;
    const body = new URLSearchParams(new FormData(event.target));
    void busy(event.submitter, t('正在提交…'), async () => {
      const response = await fetch(endpoint, {method: 'POST', headers: {Accept: 'text/plain'}, body, redirect: 'error'});
      if (response.status === 401) { location.replace('/login'); return; }
      if (!response.headers.get('Content-Type')?.startsWith('text/plain')) throw new Error(t('服务暂不可用，请稍后重试。'));
      const text = await response.text();
      if (!response.ok) throw new Error(text.trim());
      manage.close();
      if (deleting) row.remove();
      else setName(text);
      refreshList();
      if (deleting || row.hidden) (table.hidden ? opener : document.querySelector('#list-filter')).focus({preventScroll: true});
    });
  };

  async function busy(active, message, work) {
    if (manage.hasAttribute('aria-busy')) return;
    manage.setAttribute('aria-busy', 'true');
    manageError.hidden = true;
    const buttons = manage.querySelectorAll('button');
    const label = active.lastChild.textContent;
    active.lastChild.textContent = message;
    for (const button of buttons) button.disabled = true;
    try { await work(); }
    catch (err) {
      manageError.textContent = err instanceof TypeError ? t('未能连接服务，请重试。') : err.message;
      manageError.hidden = false;
    } finally {
      active.lastChild.textContent = label;
      for (const button of buttons) button.disabled = false;
      manage.removeAttribute('aria-busy');
      updateActions();
    }
  }
}

async function libraryRequest(path, options) {
  let response;
  try {
    response = await fetch(path, {redirect: 'error', ...options});
  } catch {
    throw new Error(t('未能连接服务，请重试。'));
  }
  if (response.status === 401) location.replace('/login');
  if (!response.headers.get('content-type')?.includes('application/json')) {
    throw new Error(t('未能读取资料库服务响应，请稍后重试。'));
  }
  const data = await response.json();
  if (response.ok) return data;
  if (data.RetCode === 3000) throw new Error(t('已有同名资料库，请换一个名称。'));
  if (data.RetCode === 3001) throw new Error(t('此创建请求已用于其他名称，请重新打开列表。'));
  if (response.status === 400) throw new Error(t(options ? '请输入有效的资料库名称（1–128 字）。' : '分页链接已失效，请重新打开第一页。'));
  throw new Error(t('服务暂不可用，请稍后重试。'));
}
