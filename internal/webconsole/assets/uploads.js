import {t} from './i18n.js';
import {fileIcon} from './file-icon.js';
import {formatBytes} from './byte-size.js';
import {pickedFolders, droppedFolder, folderManifest} from './folder-upload.js';

const blockSize = 4 * 1024 * 1024;

export function bindUploads(api, directory, refresh) {
  const picker = document.querySelector('#upload-input');
  const choose = document.querySelector('#upload-files');
  const folderPicker = document.querySelector('#folder-input');
  const chooseFolder = document.querySelector('#upload-folder');
  const panel = document.querySelector('#upload-panel');
  const list = document.querySelector('#upload-list');
  const toggle = document.querySelector('#upload-toggle');
  const close = document.querySelector('#upload-close');
  const drop = document.querySelector('#upload-drop');
  const batches = [];
  let running = false, pending = 0, done = 0;

  choose.onclick = () => picker.click();
  chooseFolder.onclick = () => folderPicker.click();
  folderPicker.onchange = () => {
    try {
      if (!folderPicker.files.length) throw new Error(t('未读取到文件。要保留空文件夹，请将文件夹拖到这里。'));
      enqueue(pickedFolders(folderPicker.files));
    }
    catch (error) { folderError(error); }
    folderPicker.value = '';
  };
  function folderError(error) {
    const message = document.querySelector('#file-message');
    message.textContent = error instanceof DOMException ? t('无法读取文件夹，请重新选择。') : error.message;
    message.hidden = false;
    message.scrollIntoView({block: 'nearest'});
  }
  picker.onchange = () => {
    enqueue(Array.from(picker.files));
    picker.value = '';
  };
  toggle.onclick = () => expand(list.hidden);
  close.onclick = () => {
    panel.hidden = true;
    list.replaceChildren();
    done = 0;
    choose.focus({preventScroll: true});
  };

  // Never let a file drop navigate away, even in search or a pinned snapshot.
  function canDrop() {
    return !choose.closest('[hidden]') && !document.querySelector('dialog[open]');
  }
  document.addEventListener('dragover', event => {
    if (!event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    drop.hidden = !canDrop();
    event.dataTransfer.dropEffect = drop.hidden ? 'none' : 'copy';
  });
  document.addEventListener('dragleave', event => { if (!event.relatedTarget) drop.hidden = true; });
  document.addEventListener('drop', async event => {
    drop.hidden = true;
    if (!event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    if (!canDrop()) return;
    const entries = Array.from(event.dataTransfer.items).filter(item => item.kind === 'file');
    const dropped = entries.length ? entries.map(item => {
      const entry = item.webkitGetAsEntry?.();
      return entry?.isDirectory ? entry : item.getAsFile();
    }).filter(Boolean) : Array.from(event.dataTransfer.files);
    const files = [];
    for (const item of dropped) {
      try { files.push(item.isDirectory ? await droppedFolder(item) : item); }
      catch (error) { folderError(error); }
    }
    enqueue(files);
  });
  window.addEventListener('beforeunload', event => {
    if (pending) event.preventDefault();
  });

  function expand(open) {
    toggle.setAttribute('aria-expanded', String(open));
    list.hidden = !open;
  }

  function summarize() {
    const total = list.childElementCount;
    toggle.querySelector('span').textContent = pending ? t('上传中，还剩 %s 项', pending) : t('已上传 %s / %s 项', done, total);
    close.hidden = !!pending;
  }

  function enqueue(files) {
    if (!files.length) return;
    panel.hidden = false;
    expand(true);
    pending += files.length;
    for (let i = 0; i < files.length; i += 1000) batches.push(files.slice(i, i + 1000).map(taskFor));
    summarize();
    if (!running) drain();
  }

  function taskFor(file) {
    const row = document.querySelector('#upload-row').content.firstElementChild.cloneNode(true);
    const name = file.name.normalize('NFC');
    const label = row.querySelector('bdi');
    const message = row.querySelector('p');
    const action = row.querySelector('button');
    const bar = row.querySelector('progress');
    const controller = new AbortController();
    label.textContent = label.title = name;
    row.querySelector('use').setAttribute('href', `#i-${file.isDirectory ? 'folder' : fileIcon(name)}`);
    row.dataset.state = 'pending';
    bar.setAttribute('aria-label', t('%s 的上传进度', name));
    message.textContent = t('等待上传');
    action.setAttribute('aria-label', t('取消上传 %s', name));
    action.onclick = () => {
      controller.abort();
      finish('cancelled', t('已取消'), true);
    };
    list.append(row);

    function finish(state, text, retry = false) {
      pending--;
      if (state === 'done') done++;
      row.dataset.state = state;
      message.textContent = text;
      bar.hidden = true;
      action.onclick = null;
      action.hidden = !retry;
      if (retry) {
        action.textContent = t('重试');
        action.setAttribute('aria-label', t('重新上传 %s', name));
        action.onclick = () => { row.remove(); enqueue([file]); };
      }
      summarize();
    }

    async function upload(target, batch) {
      const {signal} = controller;
      if (signal.aborted) return;
      if (row.offsetTop + row.offsetHeight > list.scrollTop + list.clientHeight) list.scrollTop = row.offsetTop;
      if (!file.isDirectory && file.size > 2 ** 40) return finish('failed', t('文件超过 1 TiB。'));
      if (target.Type === 'Invalid') return finish('failed', t('文件名或路径无效，请改名后再试。'));
      let manifest;
      let changed = false;
      for (;;) {
        // A folder is published as one tree. It must never replace an existing file.
        if (file.isDirectory) target.Version = '';
        const mode = await chooseMode(target, batch, changed);
        signal.throwIfAborted();
        if (mode === 'skip') return finish('skipped', t('已跳过'));
        if (!manifest) {
          message.textContent = t('正在准备上传…');
          bar.hidden = false;
          const started = performance.now();
          const send = (item, progress) => sendBlocks(api, item, signal, progress);
          const progress = loaded => {
            const seconds = Math.max(0.1, (performance.now() - started) / 1000);
            bar.value = loaded / file.size;
            message.textContent = `${Math.floor(bar.value * 100)}% · ${formatBytes(loaded)} / ${formatBytes(file.size)} · ${formatBytes(loaded / seconds)}/s`;
          };
          manifest = file.isDirectory ? await folderManifest(file, signal, send, progress) :
            {Size: file.size, Blocks: await send(file, progress), Version: mode === 'replace' ? target.Version : ''};
          signal.throwIfAborted();
        }
        // Once publication starts, aborting the request cannot undo a committed Head.
        action.hidden = true;
        bar.hidden = true;
        message.textContent = t('正在保存…');
        batch.refresh = true;
        if (!file.isDirectory) manifest.Version = mode === 'replace' ? target.Version : '';
        const result = await post(file.isDirectory ? `${api}/folders` : api, {
          Directory: directory, Name: name, Mode: mode, ...manifest,
        });
        if (result.status === 412) {
          // A batch choice never approves a new version observed after transfer.
          [target] = await checkNames([name]);
          if (!target.Type) throw new Error(t('目录已变更，请核对后重试。'));
          changed = true;
          continue;
        }
        if (result.status === 503 && (await result.json()).Reason === 'DAVLocked') {
          throw new Error(t('文件正在网络盘中编辑，请关闭后重试。'));
        }
        if (!result.ok) throw uploadError(result.status);
        const {Name, CommitId} = await result.json();
        if (!Name || !CommitId) throw new Error(t('未能确认上传结果，请先检查文件列表。'));
        label.textContent = label.title = Name;
        return finish('done', t('已上传') + ' · ' + formatBytes(file.size));
      }
    }
    function fail(error) {
      if (controller.signal.aborted) return;
      const interrupted = error instanceof TypeError || error instanceof SyntaxError || error instanceof DOMException;
      const fallback = action.hidden ? t('未能确认上传结果，请先检查文件列表。') : t('上传失败，请重试。');
      finish('failed', interrupted ? fallback : error.message, true);
    }
    return {name, upload, fail};
  }

  async function checkNames(names) {
    const response = await post(`${api}/check`, {Directory: directory, Names: names});
    if (!response.ok) throw uploadError(response.status);
    return (await response.json()).Targets;
  }

  async function drain() {
    running = true;
    while (batches.length) {
      const tasks = batches.shift();
      const batch = {multiple: tasks.length > 1};
      let targets;
      try {
        targets = await checkNames(tasks.map(task => task.name));
      } catch (error) {
        for (const task of tasks) task.fail(error);
        continue;
      }
      for (const [i, task] of tasks.entries()) {
        try { await task.upload(targets[i], batch); }
        catch (error) { task.fail(error); }
      }
      if (batch.refresh) refresh();
    }
    running = false;
  }

  return {enable() {
    choose.hidden = false;
    chooseFolder.hidden = !('webkitdirectory' in folderPicker);
    document.querySelector('.upload-hint').hidden = false;
  }};
}

function post(url, data) {
  return fetch(url, {
    method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(data),
    redirect: 'error', signal: AbortSignal.timeout(180000),
  });
}

async function chooseMode(target, batch, changed) {
  if (!target.Type) return 'create';
  if (!changed && batch.mode && (batch.mode !== 'replace' || target.Version)) return batch.mode;
  const dialog = document.querySelector('#upload-conflict');
  const all = dialog.querySelector('input');
  all.checked = false;
  all.closest('label').hidden = changed || !batch.multiple;
  dialog.querySelector('[value="replace"]').hidden = !target.Version;
  dialog.querySelector('h2').textContent = t(changed ? '云端文件已变更，请重新选择' : '名称冲突');
  dialog.querySelector('strong').textContent = target.Name;
  const modified = new Date(target.ModifiedAt).toLocaleString(document.documentElement.lang);
  dialog.querySelector('p').textContent = target.Version ? t('已有同名文件，修改于 %s。替换后可从历史版本找回原文件。', modified) : t('已有同名或仅大小写不同的条目。保留两个会给新条目添加编号。');
  // Closing with Escape skips this file and never changes the batch choice.
  let choice = 'skip';
  dialog.querySelector('form').onsubmit = event => {
    event.preventDefault();
    choice = event.submitter.value;
    if (all.checked) batch.mode = choice;
    dialog.close();
  };
  dialog.showModal();
  await new Promise(resolve => dialog.addEventListener('close', resolve, {once: true}));
  return choice;
}

async function sendBlocks(api, file, signal, progress) {
  const blocks = [];
  const sent = new Map();
  for (let start = 0; start < file.size; start += blockSize) {
    const blob = file.slice(start, start + blockSize, 'application/octet-stream');
    const digest = await crypto.subtle.digest('SHA-256', await blob.arrayBuffer());
    signal.throwIfAborted();
    const id = Array.from(new Uint8Array(digest), b => b.toString(16).padStart(2, '0')).join('');
    if (!sent.has(id)) {
      const receipt = await sendBlock(`${api}/blocks`, blob, id, signal, n => progress(start + n));
      sent.set(id, receipt);
    }
    blocks.push(sent.get(id));
    progress(start + blob.size);
  }
  return blocks;
}

function sendBlock(url, blob, id, signal, progress) {
  return new Promise((resolve, reject) => {
    const request = new XMLHttpRequest();
    const cancel = () => request.abort();
    signal.addEventListener('abort', cancel, {once: true});
    request.open('POST', url);
    request.setRequestHeader('Filecloud-Block-Id', id);
    request.responseType = 'json';
    request.timeout = 180000;
    request.upload.onprogress = event => progress(event.loaded);
    request.onloadend = () => {
      signal.removeEventListener('abort', cancel);
      if (signal.aborted) reject(signal.reason);
      else if (request.status === 200 && request.response?.Receipt) resolve(request.response.Receipt);
      else reject(uploadError(request.status));
    };
    request.send(blob);
  });
}

function uploadError(status) {
  const reason = {
    400: '文件名或上传信息无效，请检查后重试。', 401: '登录已过期，请重新登录。',
    404: '找不到该资料库或目录。', 409: '文件夹内存在同名或仅大小写不同的条目。', 413: '文件或目录超出大小限制。',
    422: '内容校验失败，请重试。',
    429: '服务繁忙，请稍后重试。', 503: '服务暂不可用，请稍后重试。',
  };
  return new Error(t(reason[status] || '上传失败，请重试。'));
}
