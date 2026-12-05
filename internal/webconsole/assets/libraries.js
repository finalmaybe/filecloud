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
  const empty = !table.tBodies[0].rows.length;
  table.hidden = empty;
  document.querySelector('#empty-libraries').hidden = !empty;
  document.querySelector('.list-footer').hidden = empty;
  document.querySelector('#list-status').hidden = true;
  const filter = document.querySelector('#list-filter');
  filter.closest('label').hidden = empty;
  if (!empty) filter.dispatchEvent(new Event('input'));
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

function appendLibrary(library) {
  const row = document.querySelector('#library-row').content.firstElementChild.cloneNode(true);
  row.querySelector('.entry-link').href = `/libraries/${library.LibraryId}`;
  row.querySelector('.entry-name').textContent = library.Name;
  const size = row.querySelector('.entry-size');
  if (library.HeadCommitId) {
    size.dataset.sizeUrl = `/v1/libraries/${library.LibraryId}/size?` + new URLSearchParams({CommitId: library.HeadCommitId});
  } else {
    setByteSize(size, '0');
  }
  setLocalTime(row.querySelector('time'), library.CreatedAt);
  const toggle = row.querySelector('summary');
  toggle.setAttribute('aria-label', t('%s 的更多操作', library.Name));
  row.querySelector('button').addEventListener('click', () => {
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
