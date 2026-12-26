import {t} from './i18n.js';
import {fileIcon} from './file-icon.js';
import {setLocalTime} from './local-time.js';
import {setByteSize} from './byte-size.js';
import {bindTrashSelection} from './trash-selection.js';
import {pageEnd} from './page-end.js';
import {showLinkFeedback} from './share-links.js';

function formatEntries(root) {
  for (const time of root.querySelectorAll('time[datetime]')) setLocalTime(time);
  for (const file of root.querySelectorAll('[data-file-icon]')) {
    const name = file.querySelector('.entry-name').textContent;
    file.querySelector('use').setAttribute('href', `#i-${fileIcon(name)}`);
  }
}
formatEntries(document);

// Trash and standalone history use the same server-rendered rows and actions on every page.
function followHTMLPages(end, append) {
  const follow = url => {
    if (!url) return;
    end.append(pageEnd(async () => {
      const response = await fetch(url, {redirect: 'error'});
      if (!response.ok) throw new Error(t('未能读取下一批，请重试。'));
      const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
      formatEntries(doc);
      append(doc);
      follow(doc.querySelector('#list-end')?.dataset.nextUrl);
    }));
  };
  follow(end.dataset.nextUrl);
}
const historyEnd = document.querySelector('.version-standalone #list-end');
if (historyEnd) followHTMLPages(historyEnd, doc => {
  const page = doc.querySelector('.version-page');
  if (page.querySelector('.version-row') || !doc.querySelector('#list-end').dataset.nextUrl) historyEnd.before(page);
});

const navToggle = document.querySelector('#nav-toggle');
if (navToggle) {
  navToggle.hidden = false;
  navToggle.addEventListener('click', () => {
    navToggle.setAttribute('aria-expanded', String(navToggle.getAttribute('aria-expanded') !== 'true'));
  });
  document.querySelector('#sidebar').addEventListener('keydown', event => {
    if (event.key === 'Escape' && navToggle.offsetWidth) {
      navToggle.setAttribute('aria-expanded', 'false');
      navToggle.focus();
    }
  });
}

const retentionForm = document.querySelector('#retention-form');
if (retentionForm) {
  const permanent = retentionForm.elements.namedItem('permanent');
  const historyDays = retentionForm.elements.namedItem('history');
  const syncHistoryDays = () => { historyDays.disabled = permanent.checked; };
  syncHistoryDays();
  permanent.addEventListener('change', syncHistoryDays);
}

const entries = document.querySelector('.entry-table tbody');
const filter = document.querySelector('#list-filter');
if (entries && filter) {
  filter.closest('label').hidden = entries.closest('table').hidden;
  const updateFilter = () => {
    const query = filter.value.trim().toLowerCase();
    let visible = 0;
    for (const row of entries.rows) {
      const searchable = row.dataset.path ?? row.querySelector('.entry-name').textContent;
      row.hidden = !searchable.toLowerCase().includes(query);
      if (!row.hidden) visible++;
    }
    const end = document.querySelector('#list-end');
    if (end) end.hidden = !!query;
    document.querySelector('#visible-count').textContent = visible;
    document.querySelector('#filter-empty').hidden = visible !== 0;
  };
  filter.addEventListener('input', updateFilter);
  if (entries.closest('.trash-list')) {
    updateFilter();
    const updateSelection = enableTrashActions(entries, filter);
    followHTMLPages(document.querySelector('#list-end'), doc => {
      const rows = doc.querySelectorAll('.trash-list tbody tr');
      for (const row of rows) {
        row.querySelector('.trash-select').hidden = row.querySelector('.trash-delete-one').hidden = false;
        entries.append(row);
      }
      updateFilter();
      updateSelection();
    });
  }
}

function enableTrashActions(entries, filter) {
  const batch = document.getElementById('trash-delete-selected');
  const restore = document.getElementById('trash-restore-selected');
  const deleteDialog = document.getElementById('trash-delete-dialog');
  const restoreDialog = document.getElementById('trash-restore-dialog');
  const limit = document.getElementById('trash-limit');
  let opener;

  const all = document.getElementById('trash-select-all');
  let selected = [];
  const updateSelection = bindTrashSelection(entries, all, items => {
    selected = items;
    limit.hidden = items.length <= 100;
    restore.disabled = batch.disabled = !items.length || !limit.hidden;
    restore.textContent = t('恢复所选（%s）', items.length);
    batch.textContent = t('永久删除所选（%s）', items.length);
  });
  const confirm = (dialog, items, label, trigger) => {
    const form = dialog.querySelector('form');
    form.querySelector('.trash-target').textContent = label;
    form.querySelector('.trash-ids').replaceChildren(...items.map(id => {
      const input = document.createElement('input');
      input.type = 'hidden';
      input.name = 'id';
      input.value = id;
      return input;
    }));
    form.elements.namedItem('filter').value = filter.value;
    opener = trigger;
    dialog.showModal();
  };
  for (const control of entries.querySelectorAll('.trash-select, .trash-delete-one')) control.hidden = false;
  entries.addEventListener('click', event => {
    const button = event.target.closest('.trash-delete-one');
    if (!button) return;
    const row = button.closest('tr');
    const menu = button.closest('.row-actions');
    menu.open = false;
    const summary = menu.querySelector('summary');
    summary.focus({preventScroll: true});
    confirm(deleteDialog, [row.querySelector('.trash-select').value], row.dataset.path, summary);
  });
  batch.closest('.trash-batch-tools').hidden = false;
  for (const [button, dialog] of [[restore, restoreDialog], [batch, deleteDialog]]) {
    button.addEventListener('click', () => {
      if (selected.length) confirm(dialog, selected, t('已选择 %s 个条目', selected.length), button);
    });
    dialog.querySelector('button[type="button"]').addEventListener('click', () => dialog.close());
    dialog.addEventListener('close', () => opener?.focus({preventScroll: true}));
  }
  filter.addEventListener('input', updateSelection);
  updateSelection();
  return updateSelection;
}

for (const image of document.querySelectorAll('.avatar-badge img')) {
  const showFallback = () => image.remove();
  image.addEventListener('error', showFallback, {once: true});
  if (image.complete && image.naturalWidth === 0) showFallback();
}

const openMenu = '.account-menu[open], .row-actions[open]';
document.addEventListener('toggle', event => {
  const menu = event.target;
  if (!menu.matches(':is(.files, .libraries, .share-list) .row-actions[open]')) return;
  const rect = menu.querySelector('summary').getBoundingClientRect();
  const height = menu.querySelector('.action-list').offsetHeight + 12;
  menu.classList.toggle('above', innerHeight - rect.bottom < height && rect.top > height);
}, true);
const dismissOutside = event => {
  const open = document.querySelector(openMenu);
  if (open && !open.contains(event.target)) open.open = false;
};
document.addEventListener('click', dismissOutside);
document.addEventListener('focusin', dismissOutside);
document.addEventListener('keydown', event => {
  const open = document.querySelector(openMenu);
  if (!open) return;
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
    const items = Array.from(open.querySelectorAll('.action-list :is(button:enabled, a[href])')).filter(item => !item.hidden);
    if (!items.length) return;
    event.preventDefault();
    const index = items.indexOf(event.target);
    const next = event.key === 'ArrowDown' ? index + 1 : (index < 0 ? 0 : index) - 1;
    items[(next + items.length) % items.length].focus();
  } else if (event.key === 'Escape') {
    event.preventDefault();
    open.open = false;
    open.querySelector('summary').focus();
  }
});

const issuedCredential = document.getElementById('issued-credential');
if (issuedCredential) {
  // The server renders it open so the one-time password is also visible without JavaScript.
  issuedCredential.removeAttribute('open');
  const done = issuedCredential.querySelector('form');
  done.method = 'dialog';
  issuedCredential.addEventListener('close', () => location.replace(done.action));
  issuedCredential.showModal();
}

const listDialogs = document.querySelector('.trash-list, [data-list-dialogs]');
if (listDialogs) {
  listDialogs.addEventListener('click', event => {
    const button = event.target.closest('button[commandfor]');
    if (!button) return;
    event.preventDefault();
    const dialog = document.getElementById(button.getAttribute('commandfor'));
    if (button.getAttribute('command') === 'close') {
      dialog.close();
      return;
    }
    const menu = button.closest('.row-actions');
    if (menu) {
      menu.open = false;
      menu.querySelector('summary').focus({preventScroll: true});
    }
    dialog.querySelector('form')?.reset();
    dialog.querySelector('[data-copy-status]')?.replaceChildren();
    dialog.showModal();
  });
}

const versionSidebar = document.querySelector('#version-sidebar');
if (versionSidebar) enableVersionSidebar(versionSidebar);

function enableVersionSidebar(sidebar) {
  const workspace = sidebar.closest('.file-workspace');
  const close = sidebar.querySelector('#close-versions');
  const content = sidebar.querySelector('#version-content');
  const status = sidebar.querySelector('#version-status');
  const fallback = sidebar.querySelector('#version-fallback');
  let selectedRow, opener, request;

  workspace.addEventListener('click', async event => {
    const link = event.target.closest('.open-versions, .show-info');
    if (!link || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    selectedRow?.classList.remove('viewing-versions');
    selectedRow = link.closest('tr');
    selectedRow.classList.add('viewing-versions');
    sidebar.querySelector('#version-filename').textContent = selectedRow.querySelector('.entry-name').textContent;
    const menu = link.closest('.row-actions');
    opener = menu ? menu.querySelector('summary') : link;
    if (menu) menu.open = false;
    content.replaceChildren();
    sidebar.hidden = false;
    sidebar.scrollTop = 0;
    close.focus();

    request?.abort();
    request = new AbortController();
    const {signal} = request;
    const inspect = link.matches('.show-info');
    const heading = t(inspect ? '显示简介' : '文件历史版本');
    sidebar.querySelector('.version-heading p').textContent = heading;
    sidebar.setAttribute('aria-label', heading);
    fallback.hidden = true;
    if (inspect) {
      status.textContent = '';
      content.removeAttribute('aria-busy');
      await showInfo(content, link, selectedRow, workspace.dataset.api.replace(/\/files$/, ''), signal);
      return;
    }
    const pageURL = new URL(link.href);
    const query = new URLSearchParams({CommitId: pageURL.searchParams.get('commit'), Path: pageURL.searchParams.get('path')});
    async function appendPage(cursor) {
      if (cursor) query.set('PageToken', cursor);
      const response = await fetch(`${sidebar.dataset.api}?${query}`, {signal, redirect: 'error'});
      if (!response.ok) throw new Error(t('未能读取下一批，请重试。'));
      const {FileHistory} = await response.json();
      if (signal.aborted) return;
      if (!cursor || FileHistory.Versions.length || !FileHistory.NextPageToken)
        content.append(renderVersionPage(FileHistory, pageURL));
      if (FileHistory.NextPageToken) content.append(pageEnd(() => appendPage(FileHistory.NextPageToken)));
    }
    fallback.hidden = true;
    status.textContent = t('正在读取版本记录…');
    content.setAttribute('aria-busy', 'true');
    try {
      await appendPage();
      if (signal.aborted) return;
      status.textContent = '';
    } catch {
      if (signal.aborted) return;
      status.textContent = t('未能读取这批记录。可打开该文件的历史版本重试。');
      fallback.href = link.href;
      fallback.hidden = false;
    } finally {
      if (!signal.aborted) content.removeAttribute('aria-busy');
    }
  });

  close.addEventListener('click', () => {
    request?.abort();
    content.replaceChildren();
    sidebar.hidden = true;
    selectedRow.classList.remove('viewing-versions');
    opener.focus({preventScroll: true});
  });
  sidebar.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !sidebar.querySelector(':popover-open')) close.click();
  });
}

async function showInfo(content, link, row, api, signal) {
  const {path,commit} = link.dataset;
  const list = document.createElement('dl');
  list.className = 'file-info';
  function item(label, value) {
    const dt = document.createElement('dt'), dd = document.createElement('dd');
    dt.textContent = t(label);
    dd.textContent = value;
    list.append(dt,dd);
    return dd;
  }
  const preview = row.querySelector('.open-preview');
  const query = new URLSearchParams({Path:path,CommitId:commit});
  if (preview && /\.(png|jpe?g|gif|webp)$/i.test(path)) {
    const img = new Image();
    img.alt = '';
    img.className = 'info-photo';
    img.onerror = () => img.remove();
    img.src = `${api}/thumbnail?${query}`;
    content.append(img);
  }
  item('位置', path);
  const size = item('大小',row.querySelector('.entry-size').textContent);
  item('修改时间',row.querySelector('time').textContent);
  const version = item('版本',commit.slice(0,12));
  version.title = commit;
  const count = item('当前有效链接','…');
  content.append(list);
  if (preview) {
    const history = document.createElement('button');
    history.textContent = t('版本历史');
    history.onclick = () => row.querySelector('.open-versions').click();
    content.append(history);
  }
  try {
    const response = await fetch(`${api}/marks?${new URLSearchParams({Path:path})}`, {signal,redirect:'error'});
    if (!response.ok) throw new Error();
    count.textContent = (await response.json()).ActiveLinks;
  } catch { count.textContent = t('暂不可用'); }
  if (!preview && !signal.aborted && !row.querySelector('.entry-size').title) {
    try {
      const response = await fetch(`${api}/size?${query}`, {signal,redirect:'error'});
      if (!response.ok) throw new Error();
      setByteSize(size, (await response.json()).Size);
    } catch { size.textContent = t('大小暂不可用'); }
  } else size.textContent = row.querySelector('.entry-size').textContent;
}

function renderVersionPage(history, pageURL) {
  const page = document.querySelector('#version-page-template').content.firstElementChild.cloneNode(true);
  if (history.Current) {
    const intro = document.querySelector('#current-version-template').content.cloneNode(true);
    intro.querySelector('.version-path').textContent = history.Path;
    fillRevision(intro, history.Current);
    page.prepend(intro);
  }
  const list = page.querySelector('.version-list');
  for (const version of history.Versions) {
    const row = document.querySelector('#version-entry-template').content.firstElementChild.cloneNode(true);
    row.querySelector('strong').textContent = t({added: '新增文件', content: '内容更新', 'modified-time': '修改时间变更'}[version.Change]);
    setLocalTime(row.querySelector('time'), version.CreatedAt);
    fillRevision(row, version);
    const base = pageURL.pathname;
    const params = new URLSearchParams({commit: version.CommitId, path: history.Path});
    row.querySelector('.version-download').href = `${base}/download?${params}`;
    const actions = row.querySelector('.version-actions');
    actions.id = `version-menu-${version.CommitId}`;
    const toggle = row.querySelector('.version-menu-toggle');
    toggle.setAttribute('popovertarget', actions.id);
    const label = row.querySelector('.version-label');
    label.id = `version-label-${version.CommitId}`;
    toggle.setAttribute('aria-describedby', label.id);
    if (version.IsCurrent) {
      for (const choice of actions.querySelectorAll('details')) choice.remove();
    } else {
      actions.elements.namedItem('path').value = history.Path;
      actions.elements.namedItem('commit').value = version.CommitId;
      actions.elements.namedItem('anchor').value = history.AnchorCommitId;
      actions.querySelector('.version-restore').formAction = `${base}/restore`;
    }
    if (version.Message) {
      const message = row.querySelector('.version-message');
      message.querySelector('span').textContent = version.Message;
      message.hidden = false;
    }
    list.append(row);
  }
  list.hidden = !history.Versions.length;
  page.querySelector('.no-changes').hidden = !!history.Versions.length;
  page.querySelector('.history-end').hidden = !!history.NextPageToken;
  return page;
}

function fillRevision(root, revision) {
  root.querySelector('.file-id').textContent = revision.FileId;
  root.querySelector('.commit-id').textContent = revision.CommitId;
  setLocalTime(root.querySelector('.modified-at time'), revision.ModifiedAt);
}

const versionConfirm = document.querySelector('#version-confirm');
if (versionConfirm) enableVersionConfirmation(versionConfirm);

function enableVersionConfirmation(dialog) {
  const confirm = dialog.querySelector('[type="submit"]');
  const cancel = dialog.querySelector('[type="button"]');
  const error = dialog.querySelector('[role="alert"]');
  const notice = document.querySelector('#version-notice');
  let noticeTimer;
  cancel.addEventListener('click', () => dialog.close());
  dialog.addEventListener('cancel', event => { if (cancel.disabled) event.preventDefault(); });
  document.addEventListener('click', event => {
    const menu = event.target.closest('.version-actions');
    if (!menu) return;
    if (event.target.closest('.version-download')) {
      menu.hidePopover();
      return;
    }
    const choice = event.target.closest('summary');
    if (!choice) return;
    event.preventDefault();
    const details = choice.parentElement;
    const source = details.querySelector('button');
    const row = menu.closest('.version-row');
    dialog.querySelector('h2').textContent = t('%s？', choice.textContent);
    dialog.querySelector('strong').textContent = menu.elements.namedItem('path').value;
    setLocalTime(dialog.querySelector('time'), row.querySelector('time').dateTime);
    dialog.querySelector('code').textContent = menu.elements.namedItem('commit').value.slice(0, 12);
    dialog.querySelector('#version-confirm-effect').textContent = details.querySelector('p').textContent;
    confirm.textContent = source.textContent;
    const deleting = details.classList.contains('destructive');
    error.textContent = '';
    confirm.classList.toggle('destructive', deleting);
    confirm.type = deleting ? 'button' : 'submit';
    confirm.onclick = deleting ? () => deleteVersion(menu) : null;
    confirm.setAttribute('form', menu.id);
    if (!deleting) confirm.formAction = source.formAction;
    menu.hidePopover();
    row.querySelector('.version-menu-toggle').focus({preventScroll: true});
    dialog.showModal();
  });

  async function deleteVersion(menu) {
    const data = new FormData(menu);
    const query = new URLSearchParams({Path: data.get('path'), AnchorCommitId: data.get('anchor')});
    const url = `${menu.closest('[data-api]').dataset.api}/${data.get('commit')}?${query}`;
    cancel.disabled = confirm.disabled = true;
    confirm.textContent = t('正在删除…');
    error.textContent = '';
    try {
      const response = await fetch(url, {method: 'DELETE', redirect: 'error'});
      if (response.status !== 204) {
        const messages = {401: '登录已过期，请重新登录。', 404: '找不到该版本，请重新打开版本列表。',
          409: '当前版本不能删除。', 412: '资料库已更新，请重新打开文件列表后再操作。', 429: '服务繁忙，请稍后重试。'};
        error.textContent = t(messages[response.status] || '暂时无法删除版本，请稍后重试。');
        return;
      }
    } catch {
      error.textContent = t('未能确认删除结果，请重新打开版本列表核对。');
      return;
    } finally {
      cancel.disabled = confirm.disabled = false;
      confirm.textContent = t('确认删除');
    }
    finishVersionDeletion(dialog, menu.closest('.version-row'));
    notice.textContent = t('版本已删除');
    clearTimeout(noticeTimer);
    noticeTimer = setTimeout(() => { notice.textContent = ''; }, 4000);
  }
}

function finishVersionDeletion(dialog, row) {
  const list = row.parentElement;
  const page = list.parentElement;
  const neighbor = row.nextElementSibling || row.previousElementSibling;
  const focus = neighbor?.querySelector('.version-menu-toggle') || page;
  const sidebar = row.closest('#version-sidebar');
  const top = sidebar?.scrollTop;
  const {scrollX, scrollY} = window;
  dialog.close();
  row.remove();
  if (!list.childElementCount) {
    list.hidden = true;
    const empty = page.querySelector('.no-changes');
    if (empty) empty.hidden = false;
  }
  focus.focus({preventScroll: true});
  if (sidebar) sidebar.scrollTop = top;
  window.scrollTo(scrollX, scrollY);
}

for (const dialog of document.querySelectorAll('.reset-account')) {
  const form = dialog.querySelector('form');
  const submit = form.querySelector('[type="submit"]');
  const cancel = form.querySelector('[command="close"]');
  const error = form.querySelector('[role="alert"]');
  dialog.addEventListener('cancel', event => { if (submit.disabled) event.preventDefault(); });
  dialog.addEventListener('close', () => { form.reset(); error.hidden = true; });
  form.addEventListener('submit', async event => {
    event.preventDefault();
    submit.disabled = cancel.disabled = true;
    submit.textContent = t('正在重置…');
    error.hidden = true;
    try {
      const response = await fetch(form.action, {method: 'POST', headers: {Accept: 'text/plain'},
        body: new URLSearchParams(new FormData(form)), redirect: 'error'});
      if (response.status !== 204) {
        error.textContent = response.status === 403 ? t('需要管理员权限，请重新登录。') :
          response.headers.get('Content-Type')?.startsWith('text/plain') ? await response.text() : t('暂时无法重置密码，请稍后重试。');
        error.hidden = false;
        return;
      }
      const notice = document.querySelector('#account-notice');
      notice.hidden = false;
      notice.textContent = t('已重置「%s」的密码，原有会话和应用密码已失效。', form.elements.namedItem('username').value);
      dialog.close();
    } catch {
      error.textContent = t('未能确认重置结果，请检查网络连接。');
      error.hidden = false;
    } finally {
      submit.disabled = cancel.disabled = false;
      submit.textContent = t('确认');
    }
  });
}

const probe = document.querySelector('#probe');
probe?.form.addEventListener('submit', async event => {
  event.preventDefault();
  probe.disabled = true;
  probe.textContent = t('检查中…');
  await Promise.all([['live','/healthz','存活'], ['ready','/readyz','已就绪']].map(async ([id, url, ok]) => {
    let state = '未知';
    try {
      const res = await fetch(url, {cache:'no-store', credentials:'omit', redirect:'error', signal:AbortSignal.timeout(5000)});
      const data = await res.json();
      if (res.ok && data.RetCode === 0) state = ok;
      else if (id === 'ready' && res.status === 503 && data.RetCode === 5001) state = '未就绪';
    } catch { /* No probe response: the storage state is unknown. */ }
    const label = document.getElementById(id);
    label.textContent = t(state);
    label.dataset.state = state === ok ? 'ok' : state === '未就绪' ? 'warning' : 'unknown';
  }));
  setLocalTime(document.getElementById('checked'), new Date().toISOString());
  probe.textContent = t('重新检查');
  probe.disabled = false;
});

document.addEventListener('submit', event => {
  if (!event.defaultPrevented && event.submitter && !event.target.hasAttribute('data-download')) {event.submitter.disabled = true; event.submitter.textContent = t('正在提交…');}
});
window.addEventListener('pageshow', event => {if (event.persisted) location.reload();});
document.addEventListener('click', async (event) => {
  const button = event.target.closest('button[data-copy]');
  if (!button) return;
  const text = document.getElementById(button.dataset.copy);
  const row = button.closest('.share-list .workspace-item');
  let message;
  try {
    await navigator.clipboard.writeText(text.textContent);
    if (row) return showLinkFeedback(row, t('已复制'));
    message = t('已复制');
  } catch {
    if (row) text.closest('dialog').showModal();
    const range = document.createRange();
    range.selectNodeContents(text);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    message = t('已选中，请手动复制');
  }
  const status = text.closest('dialog')?.querySelector('[data-copy-status]');
  if (status) {
    const label = text.closest('dd')?.previousElementSibling;
    status.textContent = label ? t('%s：%s', label.textContent, message) : message;
  } else {
    button.textContent = message;
    document.querySelector('#feedback').textContent = message;
  }
});
