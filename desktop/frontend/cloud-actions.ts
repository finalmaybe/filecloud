import { api, box, btn, childPath, date, dialog, field, icon, load, n, nextPage, parentPath, sub, toggle } from './ui.js';

const actions = {mkdir: '新建文件夹', rename: '重命名', move: '移动', copy: '复制', delete: '移入回收站'};
export type CloudAction = keyof typeof actions;

export function changeFiles(id: string, commit: string, directory: string, action: CloudAction, names: string[], file: boolean, targetFolder?: string) {
  const editing = action === 'mkdir' || action === 'rename';
  const picking = action === 'move' || action === 'copy';
  const name = field(action === 'mkdir' ? '文件夹名称' : '新名称', 'text', names[0] || '');
  const keep = toggle('重名时保留两个，自动添加编号', false);
  const body: HTMLElement[] = [];
  const label = actions[action];
  let destination = '';
  let accept = label;

  if (editing) {
    body.push(name.label);
    accept = action === 'mkdir' ? '创建' : '重命名';
  } else {
    const summary = names.length === 1 ? names[0] : `已选 ${names.length} 项`;
    body.push(n('strong', 'cloud-target selectable', summary));
    if (names.length > 1) {
      const details = n('details', 'cloud-target', n('summary', '', '查看所选项目'));
      details.append(box('selection-preview', ...names.map(item => n('bdi', 'selectable', item))));
      body.push(details);
    }
  }
  if (action === 'delete') body.push(sub('其他设备下次同步时也会删除这些项目。保留期内可从回收站恢复。'));
  if (picking) {
    const target = box('folder-picker');
    const hint = sub('');
    function browse(dir: string) {
      destination = '';
      const list = box('folder-choices');
      const path = box('tools picker-path', n('strong', 'selectable', dir === '.' ? '资料库根目录' : dir));
      if (dir !== '.') path.prepend(btn('上一级', () => browse(parentPath(dir)), 'bare', 'back', true));
      const sameFolder = dir === directory;
      const invalid = action === 'move' && sameFolder;
      hint.textContent = invalid ? '这是原文件夹，请选择其他位置。' : sameFolder ? '复制到原文件夹会自动添加编号。' : '';
      hint.hidden = !hint.textContent;
      keep.label.hidden = sameFolder;
      target.replaceChildren(path, list);
      target.scrollTop = 0;
      target.dispatchEvent(new Event('input', {bubbles: true}));
      async function page(offset: number) {
        const d = await api.DestinationFolders(id, commit, dir, offset);
        if (!target.contains(list)) return;
        if (!offset) {
          list.replaceChildren();
          if (!invalid) destination = dir;
          target.dispatchEvent(new Event('input', {bubbles: true}));
        }
        for (const entry of d.Entries || []) {
          if (sameFolder && names.includes(entry.Name)) continue;
          const folder = btn(entry.Name, () => browse(childPath(dir, entry.Name)), 'menu-link', 'folder');
          folder.append(icon('chevron'));
          list.append(folder);
        }
        if (d.NextOffset) list.append(nextPage(() => page(d.NextOffset)));
        if (!list.childElementCount) list.append(sub('没有下级文件夹'));
      }
      load(list, () => page(0));
    }
    browse(targetFolder ?? directory);
    body.push(target, hint, keep.label);
    accept = `${label}到此处`;
  }
  const dot = name.input.value.lastIndexOf('.');
  return dialog(action === 'delete' ? '移入回收站？' : label, body, accept, {
    danger: action === 'delete',
    edit: editing ? {input: name.input, selectionEnd: file && dot > 0 ? dot : name.input.value.length} : undefined,
    valid: () => picking ? !!destination : !editing || !!name.input.value.trim() && name.input.value !== names[0],
    onAccept: async () => {
      await api.ChangeFiles(id, {Action: action, Directory: directory, CommitId: commit, Names: names,
        Name: editing ? name.input.value : '', Destination: destination, KeepBoth: picking && (destination === directory || keep.input.checked)});
    },
  });
}

export function showMarks(id: string, favorites: boolean, open: (path: string, folder: boolean, commit: string, size: string) => void, removed: (path: string) => void) {
  const list = box('folder-picker mark-list');
  const empty = sub(favorites ? '还没有收藏。' : '还没有最近访问的项目。');
  const status = n('p', 'sub');
  status.setAttribute('role', 'status');
  load(list, async () => {
    const marks = (await api.FileMarks(id) || []).filter(m => favorites ? m.Favorite : m.Visited > 0);
    list.replaceChildren();
    for (const mark of marks) {
      const file = mark.Path;
      const parent = parentPath(file);
      const name = file.split('/').at(-1)!;
      const item = btn(file, async () => {
        let offset = 0, commit = '';
        do {
          const d = await api.Files(id, commit, parent, offset, 'name');
          if (!item.isConnected) return;
          const entry = d.Entries?.find(e => e.Name === name);
          if (entry) {
            list.closest('dialog')?.close();
            open(file, entry.Type === 'Directory', d.CommitId, entry.Size);
            return;
          }
          offset = d.NextOffset;
          commit = d.CommitId;
        } while (offset);
        throw new Error('此路径已移动或删除。');
      }, 'menu-link');
      const location = parent === '.' ? '资料库根目录' : parent;
      const meta = favorites ? location : `${location} · ${date(new Date(mark.Visited).toISOString())}`;
      item.replaceChildren(icon(favorites ? 'star' : 'history'), box('', n('strong', '', name), sub(meta)));
      const row = box('tools', item);
      if (favorites) row.append(btn('取消收藏', async () => {
        await api.MarkFile(id, file, 'remove');
        const next = row.nextElementSibling || row.previousElementSibling;
        row.remove();
        removed(file);
        if (!list.childElementCount) list.append(empty);
        const focus = next?.querySelector('button') || list.closest('dialog')?.querySelector<HTMLButtonElement>('.actions button');
        focus?.focus();
        status.textContent = `已取消收藏「${name}」`;
      }, 'link'));
      list.append(row);
    }
    if (!marks.length) list.append(empty);
  });
  return dialog(favorites ? '收藏' : '最近访问', [list, status], '', {cancel: '关闭'});
}
