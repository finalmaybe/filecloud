import {t} from './i18n.js';
import {setLocalTime} from './local-time.js';

const create = document.querySelector('#new-link');
if (create) {
  const form = create.querySelector('form');
  const result = create.querySelector('.link-created');
  const title = create.querySelector('h2');
  const address = create.querySelector('#public-url');
  document.addEventListener('click', event => {
    const link = event.target.closest('.share-file, .collect-files, #collect-here');
    if (!link || event.button || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    const menu = link.closest('details');
    if (menu) {
      menu.open = false;
      menu.querySelector('summary').focus({preventScroll: true});
    }
    const query = new URL(link.href).searchParams;
    const path = query.get('path');
    title.textContent = link.textContent.trim();
    create.querySelector('bdi').textContent = path === '.' ? t('根目录') : path;
    form.action = link.href;
    form.querySelector('[data-share]').hidden = query.has('collect');
    form.querySelector('[data-collect]').hidden = !query.has('collect');
    form.hidden = false;
    result.hidden = true;
    create.showModal();
    form.elements.days.select();
  });
  create.addEventListener('close', () => {
    form.reset();
    address.textContent = '';
    result.querySelector('[data-copy-status]').textContent = '';
  });
  bindLinkForm(form, url => {
    title.textContent = title.dataset.done;
    address.textContent = url;
    form.hidden = true;
    result.hidden = false;
    result.querySelector('[data-copy]').focus();
  });
}

function localMinute(ms) {
  const local = new Date(ms);
  return new Date(ms - local.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}
for (const form of document.querySelectorAll('.link-expiry')) {
  const input = form.querySelector('[data-expires]');
  input.defaultValue = localMinute(Number(input.dataset.expires) * 1000);
  form.addEventListener('reset', () => {
    input.min = localMinute(Date.now() + 60000);
    input.max = localMinute(Date.now() + 365 * 86400000);
  });
  form.addEventListener('submit', () => {
    form.elements.expires.value = new Date(input.value).getTime() / 1000;
  });
  bindLinkForm(form, () => {
    const row = document.getElementById(form.dataset.row);
    input.defaultValue = input.value;
    setLocalTime(row.querySelector('time'), new Date(input.value).toISOString());
    row.querySelector('.expired').hidden = true;
    form.closest('dialog').close();
    showLinkFeedback(row, t('到期时间已更新'));
  });
}

function bindLinkForm(form, success) {
  const dialog = form.closest('dialog');
  const error = form.querySelector('[role=alert]');
  const submit = form.querySelector('button.action');
  const label = submit.textContent;
  dialog.addEventListener('cancel', event => { if (submit.disabled) event.preventDefault(); });
  dialog.addEventListener('close', () => { error.hidden = true; });
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (submit.disabled) return;
    error.hidden = true;
    const body = new URLSearchParams(new FormData(form));
    for (const control of form.elements) control.disabled = true;
    submit.textContent = t('正在提交…');
    try {
      const response = await fetch(form.action, {method: 'POST', headers: {Accept: 'text/plain'}, body, redirect: 'error'});
      if (response.status === 401) { location.replace('/login'); return; }
      if (response.status === 204) success();
      else if (response.status === 201) success(await response.text());
      else {
        error.textContent = response.headers.get('Content-Type')?.startsWith('text/plain')
          ? await response.text() : t('服务暂不可用，请稍后重试。');
        error.hidden = false;
      }
    } catch {
      error.textContent = t('未能确认结果，请在「我的分享」中核对。');
      error.hidden = false;
    } finally {
      for (const control of form.elements) control.disabled = false;
      submit.textContent = label;
    }
  });
}

export function showLinkFeedback(row, message) {
  const status = row.querySelector('.workspace-feedback');
  status.textContent = message;
  clearTimeout(status.timer);
  status.timer = setTimeout(() => { status.textContent = ''; }, 2500);
}
