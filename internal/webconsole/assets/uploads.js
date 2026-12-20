import {t} from './i18n.js';
import {fileIcon} from './file-icon.js';
import {formatBytes} from './byte-size.js';
import {pickedFolders, droppedFolder} from './folder-upload.js';
import {post, uploadError, uploadManifest} from './upload-transfer.js';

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
  const totalBytes = document.querySelector('#upload-total');
  const totalProgress = document.querySelector('#upload-progress');
  const retryFailed = document.querySelector('#retry-failed');
  const cancelWaiting = document.querySelector('#cancel-waiting');
  const failed = new Map(), waiting = new Set();
  let running = false, pending = 0, done = 0, bytes = 0, completed = 0;
  retryFailed.onclick = () => {
    const files = [];
    for (const [row, file] of failed) { row.remove(); bytes -= file.size; files.push(file); }
    failed.clear();
    enqueue(files);
  };
  cancelWaiting.onclick = () => { for (const action of waiting) action.click(); };

  choose.onclick = () => picker.click();
  chooseFolder.onclick = () => {
    const menu = chooseFolder.closest('details');
    menu.open = false;
    menu.querySelector('summary').focus({preventScroll: true});
    folderPicker.click();
  };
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
    done = bytes = completed = 0;
    failed.clear();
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

  function showProgress() {
    totalProgress.hidden = !pending;
    if (bytes) {
      totalProgress.max = bytes;
      totalProgress.value = completed;
    } else totalProgress.removeAttribute('value');
    totalBytes.textContent = bytes ? `${formatBytes(completed)} / ${formatBytes(bytes)}` : '';
  }

  function summarize() {
    const total = list.childElementCount;
    let title = t('上传中，还剩 %s 项', pending);
    if (!pending) {
      const summary = [t('已上传 %s / %s 项', done, total)];
      for (const [state, label] of [['failed', '失败 %s 项'], ['cancelled', '已取消 %s 项'], ['skipped', '已跳过 %s 项']]) {
        const count = list.querySelectorAll(`[data-state="${state}"]`).length;
        if (count) summary.push(t(label, count));
      }
      title = summary.join(' · ');
    }
    toggle.querySelector('span').textContent = title;
    toggle.setAttribute('aria-label', title);
    close.hidden = !!pending;
    retryFailed.hidden = !failed.size;
    cancelWaiting.hidden = !waiting.size;
    showProgress();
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
    bytes += file.size;
    waiting.add(action);
    let loadedBytes = 0;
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
      waiting.delete(action);
      completed -= loadedBytes;
      if (state === 'cancelled' || state === 'skipped') bytes -= file.size;
      if (state === 'done') { done++; completed += file.size; }
      if (state === 'failed' && retry) failed.set(row, file);
      row.dataset.state = state;
      message.textContent = text;
      bar.hidden = true;
      action.onclick = null;
      action.hidden = !retry;
      if (retry) {
        action.textContent = t('重试');
        action.setAttribute('aria-label', t('重新上传 %s', name));
        action.onclick = () => {
          if (failed.delete(row)) bytes -= file.size;
          row.remove();
          enqueue([file]);
        };
      }
      summarize();
    }

    async function upload(target, batch) {
      const {signal} = controller;
      if (signal.aborted) return;
      waiting.delete(action);
      cancelWaiting.hidden = !waiting.size;
      if (row.offsetTop + row.offsetHeight > list.scrollTop + list.clientHeight) list.scrollTop = row.offsetTop;
      if (!file.isDirectory && file.size > 2 ** 40) return finish('failed', t('文件超过 1 TiB。'));
      if (target.Type === 'Invalid') return finish('failed', t('文件名或路径无效，请改名后再试。'));
      let manifest, reused;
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
          const progress = (loaded, skipped, stage) => {
            completed += loaded - loadedBytes;
            loadedBytes = loaded;
            showProgress();
            bar.value = file.size ? loaded / file.size : 1;
            const status = `${Math.floor(bar.value * 100)}% · ${formatBytes(loaded)} / ${formatBytes(file.size)}`;
            if (stage === 'offline') message.textContent = t('网络已断开，联网后自动继续。');
            else if (stage === 'retrying') message.textContent = t('网络中断，正在重试…');
            else if (stage === 'checking') message.textContent = `${t('正在核对内容…')} ${status}`;
            else {
              const seconds = Math.max(0.1, (performance.now() - started) / 1000);
              const speed = loaded > skipped ? ` · ${formatBytes((loaded - skipped) / seconds)}/s` : '';
              message.textContent = status + speed;
            }
          };
          ({manifest, reused} = await uploadManifest(api, file, batch.challenge, signal, progress));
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
          [target] = (await checkNames([name])).Targets;
          if (!target.Type) throw new Error(t('目录已变更，请核对后重试。'));
          changed = true;
          continue;
        }
        if (result.status === 503 && (await result.json()).Reason === 'DAVLocked') {
          throw new Error(t('文件正在网络盘中编辑，请关闭后重试。'));
        }
        if (result.status >= 500) throw new Error(t('未能确认上传结果，请先检查文件列表。'));
        if (!result.ok) throw uploadError(result.status);
        const {Name, CommitId} = await result.json();
        if (!Name || !CommitId) throw new Error(t('未能确认上传结果，请先检查文件列表。'));
        label.textContent = label.title = Name;
        if (reused && reused === file.size) return finish('done', t('秒传完成') + ' · ' + formatBytes(file.size));
        const saved = reused ? ' · ' + t('复用 %s', formatBytes(reused)) : '';
        return finish('done', t('已上传') + ' · ' + formatBytes(file.size - reused) + saved);
      }
    }
    function fail(error) {
      if (controller.signal.aborted) return;
      const interrupted = error instanceof TypeError || error instanceof SyntaxError || error instanceof DOMException;
      const fallback = action.hidden ? t('未能确认上传结果，请先检查文件列表。') : t('上传失败，请重试。');
      const unknown = action.hidden && (interrupted || error.message === t('未能确认上传结果，请先检查文件列表。'));
      finish('failed', interrupted ? fallback : error.message, !unknown);
    }
    return {name, upload, fail, signal: controller.signal, message};
  }

  async function checkNames(names, tasks = []) {
    for (let attempt = 0; ; attempt++) {
      try {
        const response = await post(`${api}/check`, {Directory: directory, Names: names});
        if (response.ok) return await response.json();
        if (![429, 502, 503, 504].includes(response.status) || attempt === 3) throw uploadError(response.status);
      } catch (error) {
        if (attempt === 3 || !(error instanceof TypeError || error instanceof SyntaxError || error.name === 'TimeoutError')) throw error;
      }
      for (const task of tasks) if (!task.signal.aborted) task.message.textContent = t('网络中断，正在重试…');
      await new Promise(resolve => setTimeout(resolve, 1000 * 2 ** attempt));
      if (tasks.length && tasks.every(task => task.signal.aborted)) throw new DOMException('Cancelled', 'AbortError');
    }
  }

  async function drain() {
    running = true;
    while (batches.length) {
      const tasks = batches.shift().filter(task => !task.signal.aborted);
      if (!tasks.length) continue;
      const batch = {multiple: tasks.length > 1};
      let targets;
      try {
        const result = await checkNames(tasks.map(task => task.name), tasks);
        for (const task of tasks) if (!task.signal.aborted) task.message.textContent = t('等待上传');
        targets = result.Targets;
        batch.challenge = result.Challenge;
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
    chooseFolder.hidden = !('webkitdirectory' in folderPicker);
    document.querySelector('.upload-hint').hidden = false;
  }};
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
