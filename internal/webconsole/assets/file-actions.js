import {t} from './i18n.js';
import {bindMoves} from './file-tools.js';

// While all is set, names records exceptions, including across unloaded pages.
class FileSelection {
  names = new Set();
  all = false;
  total = 0;

  clear(all = false) {
    this.all = all;
    this.names.clear();
  }
  has(name) { return this.all !== this.names.has(name); }
  set(name, checked) {
    if (this.all === checked) this.names.delete(name);
    else this.names.add(name);
  }
  get count() { return this.all ? this.total - this.names.size : this.names.size; }
  payload() {
    return this.all ? {All: true, Except: [...this.names]} : {Names: [...this.names]};
  }
}

export function bindFileActions({api, folder, pinned, refresh, readFolders}) {
  const table = document.querySelector('#browse-list .files');
  const bar = document.querySelector('#file-selection');
  const message = document.querySelector('#file-message');
  let commit, anchor, dismiss;
  const archive = document.querySelector('#archive-download');
  // Attachment responses stay in the download manager. Only an error page loads in the frame.
  archive.onload = () => {
    if (archive.contentDocument?.URL === 'about:blank') return;
    clearTimeout(dismiss);
    message.textContent = t('打包下载失败，请刷新列表或分批下载。');
    message.hidden = false;
    message.scrollIntoView({block: 'nearest'});
  };
  const create = document.querySelector('#new-folder');
  const selection = new FileSelection();
  const all = addCheckbox(table.tHead.querySelector('[data-sort="name"]'), t('全选当前目录的所有条目'));
  all.id = 'select-all-files';

  function addCheckbox(cell, label) {
    const check = document.createElement('input');
    check.type = 'checkbox';
    check.className = 'file-check';
    check.setAttribute('aria-label', label);
    check.title = label;
    const area = document.createElement('label');
    area.className = 'check-area';
    area.append(check);
    cell.prepend(area);
    return check;
  }
  function paint() {
    const count = selection.count;
    all.checked = count > 0 && count === selection.total;
    all.indeterminate = count > 0 && count < selection.total;
    for (const check of table.tBodies[0].querySelectorAll('.file-check')) check.checked = selection.has(check.value);
    bar.hidden = !count;
    bar.querySelector('strong').textContent = t('已选择 %s 个条目', count);
  }
  function selectAll(on) {
    anchor = null;
    selection.clear(on);
    paint();
  }
  all.onchange = () => selectAll(all.checked);
  document.querySelector('#clear-selection').onclick = () => { selectAll(false); all.focus(); };
  table.tBodies[0].addEventListener('click', event => {
    const check = event.target.closest('tr')?.querySelector('.file-check');
    if (!check || event.target.matches('.check-area') || event.target.closest('details') || event.button || event.altKey) return;
    if (event.target !== check) {
      if (!(event.ctrlKey || event.metaKey || event.shiftKey)) return;
      event.preventDefault();
      event.stopPropagation();
      check.focus({preventScroll: true});
    }
    const checked = !selection.has(check.value);
    if (event.shiftKey && anchor) {
      const rows = table.tBodies[0].rows;
      const i = anchor.closest('tr').sectionRowIndex, j = check.closest('tr').sectionRowIndex;
      for (let k = Math.min(i, j); k <= Math.max(i, j); k++) selection.set(rows[k].querySelector('.file-check').value, checked);
    } else selection.set(check.value, checked);
    anchor = check;
    paint();
  }, true);
  document.addEventListener('keydown', event => {
    if (table.hidden || table.closest('[hidden]') || event.target.closest('dialog,details,input:not([type=checkbox]),textarea,[contenteditable=true]')) return;
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'a' && !event.altKey && !event.shiftKey) {
      event.preventDefault();
      selectAll(true);
    } else if (event.key === 'Escape' && selection.count) selectAll(false);
  });

  create.onclick = () => open('mkdir', {CommitId: commit, Directory: folder});
  for (const button of bar.querySelectorAll('[data-file-action]')) {
    const action = button.dataset.fileAction;
    button.hidden = pinned && action !== 'archive';
    button.onclick = () => open(action, {CommitId: commit, Directory: folder, ...selection.payload()}, selection.count);
  }

  if (!pinned) bindMoves(document.querySelector('#content'), name => selection.has(name), (name, destination) => {
    const batch = selection.has(name);
    const items = batch ? selection.payload() : {Names:[name]};
    open('move', {CommitId:commit, Directory:folder, ...items}, batch ? selection.count : 1, null, destination);
  });

  function bindRow(row, id, path, entry, search) {
    if (!search) {
      const check = addCheckbox(row.querySelector('.entry-cell'), t('选择 %s', entry.Name));
      check.value = entry.Name;
      check.checked = selection.has(entry.Name);
      if (!pinned) {
        const tr = check.closest('tr');
        tr.draggable = true;
        tr.dataset.dragName = entry.Name;
        if (entry.Type === 'Directory') tr.dataset.dropPath = path;
        tr.querySelector('.entry-link').draggable = false;
      }
    }
    const menu = row.querySelector('.row-actions');
    const summary = menu.querySelector('summary');
    for (const button of menu.querySelectorAll('[data-file-action]')) {
      const action = button.dataset.fileAction;
      button.hidden = pinned && action !== 'archive';
      button.onclick = () => {
        menu.open = false;
        summary.focus({preventScroll: true});
        const parent = path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : '.';
        open(action, {CommitId: id, Directory: parent, Names: [entry.Name]}, 1, entry);
      };
    }
  }

  function open(action, source, count, entry, destination) {
    if (action === 'archive') return downloadArchive(api + '/archive', source);
    if (pinned) return;
    const deleting = action === 'delete';
    const picking = action === 'move' || action === 'copy';
    const dialog = document.querySelector(deleting ? '#delete-dialog' : '#file-action-dialog');
    const form = dialog.querySelector('form');
    const submit = form.querySelector('[type="submit"]');
    const cancel = form.querySelector('[data-cancel]');
    const error = form.querySelector('[role="alert"]');
    const input = form.elements.namedItem('name');
    const keep = document.querySelector('#keep-both input');
    const single = entry?.Name ?? (count === 1 && source.Names?.[0]);
    const label = single ? (source.Directory === '.' ? single : `${source.Directory}/${single}`) : t('已选择 %s 个条目', count);
    const title = {mkdir: '新建文件夹', rename: '重命名', move: '移动到', copy: '复制到'};
    const confirm = {mkdir: '创建', rename: '保存', move: '移动到此处', copy: '复制到此处', delete: '确认删除'};
    let saving = false, picker;
    form.reset();
    error.hidden = true;
    cancel.disabled = submit.disabled = submit.hidden = false;
    submit.textContent = t(confirm[action]);
    if (deleting) {
      form.querySelector('#delete-target').textContent = label;
      form.querySelector('#delete-effect span').textContent = t(entry ? (entry.Type === 'Directory' ? '整个目录将作为一条记录移入回收站。' : '文件将移入回收站。') : '所选条目及其内容将移入回收站。');
    } else {
      dialog.querySelector('h2').textContent = t(title[action]);
      form.querySelector('.selection-summary').textContent = action === 'mkdir' ? t('位置：%s', folder === '.' ? t('根目录') : folder) : label;
      input.closest('label').hidden = input.disabled = picking;
      input.value = action === 'rename' ? single : '';
      document.querySelector('#destination-picker').hidden = !picking;
      if (picking) picker = bindDestination(source, action, readFolders, submit, error, destination);
    }
    cancel.onclick = () => dialog.close();
    dialog.oncancel = e => { if (saving) e.preventDefault(); };
    dialog.onclose = () => picker?.stop();
    dialog.showModal();
    if (deleting) cancel.focus();
    else if (!picking) {
      input.focus();
      const dot = input.value.lastIndexOf('.');
      input.setSelectionRange(0, entry?.Type === 'File' && dot > 0 ? dot : input.value.length);
    }
    form.onsubmit = async event => {
      event.preventDefault();
      if (saving || submit.disabled || submit.hidden) return;
      const data = {Action: action, ...source};
      if (picking) {
        data.Destination = picker.path;
        data.KeepBoth = keep.checked;
      } else if (!deleting) {
        data.Name = input.value.normalize('NFC');
        if (data.Name === single) { dialog.close(); return; }
      }
      error.hidden = true;
      saving = submit.disabled = cancel.disabled = true;
      if (picking) picker.busy(true);
      submit.textContent = t('正在提交…');
      try {
        const response = await fetch(api + '/file-actions', {
          method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(data),
          redirect: 'error', signal: AbortSignal.timeout(180000),
        });
        if (response.status === 401) return location.replace('/login');
        const result = await response.json();
        if (!response.ok) {
          const errors = {
            400: '名称或目标路径无效，请检查名称和目录层级。', 404: '找不到该资料库或目录。',
            409: picking ? '目标目录有同名条目，请更换位置或选择保留两个。' : '已有同名条目，请换一个名称。',
            412: '资料库已更新，请重新打开文件列表后再操作。', 413: '文件或目录超出大小限制。',
            429: '服务繁忙，请稍后重试。', 503: result.Reason === 'DAVLocked' ? '文件正在网络盘中编辑，请关闭后重试。' : '服务暂不可用，请稍后重试。',
          };
          error.textContent = t(errors[response.status] || '操作失败，请重试。');
          error.hidden = false;
          if (response.status === 409 && picking) keep.closest('label').hidden = false;
          if (response.status === 412) {
            submit.hidden = true;
            refresh();
          }
          return;
        }
        if (!result.CommitId) throw new Error();
        dialog.close();
        refresh();
        const notices = {mkdir: '已新建文件夹', rename: '已重命名', delete: '已移入回收站', move: '已移动到 %s', copy: '已复制到 %s'};
        message.textContent = t(notices[action], data.Destination === '.' ? t('根目录') : data.Destination);
        message.hidden = false;
        clearTimeout(dismiss);
        dismiss = setTimeout(() => { message.hidden = true; }, 4500);
      } catch {
        submit.hidden = true;
        error.textContent = t('未能确认操作结果，请先核对文件列表。');
        error.hidden = false;
        refresh();
      } finally {
        saving = submit.disabled = cancel.disabled = false;
        if (picking) picker.busy(false);
        submit.textContent = t(confirm[action]);
      }
    };
  }

  return {bindRow, reset() {
    selection.total = 0;
    create.hidden = true;
    selectAll(false);
  }, display(id, total) {
    commit = id || '';
    selection.total = total;
    create.hidden = pinned;
  }};
}

function bindDestination(source, action, readFolders, submit, error, destination) {
  const pathBar = document.querySelector('#destination-path');
  const list = document.querySelector('#destination-list');
  const status = document.querySelector('#destination-status');
  const more = document.querySelector('#destination-more');
  const keep = document.querySelector('#keep-both input');
  const selected = new Set(source.All ? source.Except : source.Names);
  let current, controller;
  function button(parent, label, path) {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = label;
    button.onclick = () => load(path);
    parent.append(button);
    return button;
  }
  async function load(path, offset = 0) {
    controller?.abort();
    controller = new AbortController();
    const {signal} = controller;
    submit.disabled = true;
    more.hidden = error.hidden = true;
    status.textContent = t('正在读取目录项…');
    if (!offset) {
      current = path;
      list.replaceChildren();
      list.scrollTop = 0;
      pathBar.replaceChildren();
      button(pathBar, t('根目录'), '.');
      if (path !== '.') {
        let prefix = '';
        for (const part of path.split('/')) {
          prefix = prefix ? `${prefix}/${part}` : part;
          pathBar.append(' / ');
          button(pathBar, part, prefix);
        }
      }
      pathBar.lastElementChild.disabled = true;
      keep.checked = action === 'copy' && path === source.Directory;
      keep.closest('label').hidden = !keep.checked;
    }
    try {
      const {Entries, NextOffset} = await readFolders(source.CommitId, path, offset, signal);
      if (signal.aborted) return;
      for (const entry of Entries) {
        const b = button(list, entry.Name, path === '.' ? entry.Name : `${path}/${entry.Name}`);
        if (path === source.Directory && selected.has(entry.Name) !== !!source.All) {
          b.disabled = true;
          b.title = t('不能选择所选文件夹或其子目录。');
        }
      }
      status.textContent = list.childElementCount ? '' : t('没有子文件夹');
      submit.disabled = action === 'move' && current === source.Directory;
      more.hidden = !NextOffset;
      more.textContent = t('加载更多文件夹');
      more.onclick = () => load(path, NextOffset);
    } catch (e) {
      if (signal.aborted) return;
      status.textContent = t('未能读取文件列表，请重试。');
      more.textContent = t('重试');
      more.hidden = false;
      more.onclick = () => load(path, offset);
    }
  }
  load(destination ?? source.Directory);
  return {get path() { return current; }, stop() { controller.abort(); }, busy(on) {
    document.querySelector('#destination-picker').inert = on;
  }};
}

function downloadArchive(api, source) {
  const form = document.createElement('form');
  form.method = 'post';
  form.action = api;
  form.target = 'archive-download';
  form.hidden = true;
  for (const [key, value] of Object.entries(source)) {
    for (const item of Array.isArray(value) ? value : [value]) {
      const input = document.createElement('input');
      input.type = 'hidden';
      input.name = key;
      input.value = item === true ? '1' : item;
      form.append(input);
    }
  }
  document.body.append(form);
  form.submit();
  form.remove();
}
