import {t} from './i18n.js';

// A drop preselects a destination in the normal move dialog. Never trust paths
// from the data transfer: the source has to be a row in this very listing.
export function bindMoves(root, selected, move) {
  let source, target;
  function highlight(node) {
    if (target === node) return;
    target?.classList.remove('move-target');
    target = node;
    target?.classList.add('move-target');
  }
  function clear() {
    source = null;
    highlight(null);
  }
  root.ondragstart = event => {
    clear();
    if (event.target.closest('button,details,input,[contenteditable]')) return;
    source = event.target.closest('[data-drag-name]');
    if (!source) return;
    event.dataTransfer.effectAllowed = 'move';
    event.dataTransfer.setData('application/x-filecloud-item', 'move');
  };
  root.ondragenter = root.ondragover = event => {
    if (!source?.isConnected || event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    const folder = event.target.closest('[data-drop-path]');
    const name = source.dataset.dragName;
    const included = folder?.hasAttribute('data-drag-name') && selected(name) && selected(folder.dataset.dragName);
    const invalid = !folder || folder === source || included;
    highlight(invalid ? null : folder);
    event.dataTransfer.dropEffect = invalid ? 'none' : 'move';
  };
  root.ondragleave = event => { if (target && !target.contains(event.relatedTarget)) highlight(null); };
  root.ondragend = clear;
  root.ondrop = event => {
    if (!source?.isConnected || event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    const name = source.dataset.dragName;
    const destination = target?.contains(event.target) ? target.dataset.dropPath : null;
    clear();
    if (destination) move(name, destination);
  };
}

const symbols = {
  folder:'M2 7V5a2 2 0 0 1 2-2h5l3 3h8a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2Z M2 9h20',
  star:'M12 3l3 6 6.6 1-4.8 4.6 1.1 6.6-5.9-3.1-5.9 3.1 1.1-6.6L2.4 10 9 9Z',
  image:'M3 3h18v18H3zM4 17l5-6 4 4 3-4 5 6M8 7h.1',
  music:'M9 17V5l11-2v12M9 17a3 2 0 1 1-6 0 3 2 0 1 1 6 0Zm11-2a3 2 0 1 1-6 0 3 2 0 1 1 6 0Z',
  work:'M3 7h18v13H3zM8 7V4h8v3M3 12h18M12 11v3',
};
const colors = {blue:'蓝色',green:'绿色',orange:'橙色',red:'红色',purple:'紫色',gray:'灰色'};
const labels = {folder:'文件夹',star:'星标',image:'图片',music:'音乐',work:'工作'};

export function paintFolder(icon, appearance) {
  const [color, symbol] = (appearance || 'blue:folder').split(':');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', symbols[symbol]);
  icon.dataset.folderColor = color;
  icon.replaceChildren(path);
}

export function customizeFolder(name, appearance, save) {
  const d = document.createElement('dialog');
  d.className = 'folder-style';
  d.setAttribute('aria-label', t('自定义文件夹'));
  const title = document.createElement('h2');
  title.textContent = name;
  const preview = document.createElementNS('http://www.w3.org/2000/svg','svg');
  preview.setAttribute('viewBox','0 0 24 24');
  preview.setAttribute('class','icon');
  preview.setAttribute('aria-hidden','true');
  let [color, symbol] = (appearance || 'blue:folder').split(':');
  const choices = document.createElement('div');
  const error = document.createElement('p');
  error.setAttribute('role','alert');
  function button(label, fn) {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = t(label);
    button.onclick = fn;
    return button;
  }
  function group(items, type, select) {
    const group = document.createElement('div');
    group.className = 'style-options';
    for (const [key,label] of Object.entries(items)) {
      const b = button(label, () => { select(key); paint(); });
      b.setAttribute('aria-label', t(label));
      b.title = t(label);
      b.dataset[type] = key;
      if (type === 'color') {
        const dot = document.createElement('span');
        dot.dataset.folderColor = key;
        b.replaceChildren(dot);
      } else {
        const icon = preview.cloneNode();
        paintFolder(icon,'blue:' + key);
        b.replaceChildren(icon);
      }
      group.append(b);
    }
    choices.append(group);
  }
  group(colors, 'color', key => color = key);
  group(labels, 'symbol', key => symbol = key);
  const actions = document.createElement('div');
  actions.className = 'style-actions';
  const reset = button('恢复默认', () => {color = 'blue'; symbol = 'folder'; paint();});
  const submit = button('保存', async () => {
    d.inert = true;
    try {
      const value = `${color}:${symbol}`;
      await save(value === 'blue:folder' ? '' : value);
      d.close();
    } catch {
      error.textContent = t('未能保存外观，请刷新目录后重试。');
    } finally { d.inert = false; }
  });
  submit.className = 'primary action';
  function paint() {
    paintFolder(preview,`${color}:${symbol}`);
    for (const b of choices.querySelectorAll('button')) {
      b.setAttribute('aria-pressed', String(b.dataset.color === color || b.dataset.symbol === symbol));
    }
    submit.disabled = `${color}:${symbol}` === (appearance || 'blue:folder');
  }
  paint();
  actions.append(reset,button('取消', () => d.close()),submit);
  d.append(preview,title,choices,error,actions);
  d.onclose = () => d.remove();
  document.body.append(d);
  d.showModal();
}
