import {t} from './i18n.js';

const maxItems = 10000;

// Keep the relative names from the browser, never the local absolute path.
export function pickedFolders(files) {
  const folders = new Map();
  for (const file of files) {
    const relative = file.webkitRelativePath;
    const slash = relative.indexOf('/');
    if (slash <= 0) throw new Error(t('无法读取文件夹，请重新选择。'));
    const root = relative.slice(0, slash);
    if (!folders.has(root)) folders.set(root, folder(root));
    add(folders.get(root), relative.slice(slash + 1), file);
  }
  return [...folders.values()];
}

function folder(name) {
  return {name, isDirectory: true, size: 0, items: []};
}

function add(root, path, file) {
  if (root.items.length >= maxItems) throw new Error(t('每个文件夹最多上传 10,000 个条目。'));
  root.items.push({path: path.normalize('NFC'), file});
  if (file) root.size += file.size;
}

export async function droppedFolder(entry) {
  const root = folder(entry.name);
  async function walk(dir, prefix) {
    const reader = dir.createReader();
    // Chromium can return only 100 entries per call. Empty directories need
    // their own manifest entries since no relative file path mentions them.
    for (;;) {
      const entries = await new Promise((resolve, reject) => reader.readEntries(resolve, reject));
      if (!entries.length) break;
      for (const child of entries) {
        const path = prefix + child.name;
        if (child.isDirectory) {
          add(root, path);
          await walk(child, path + '/');
        } else {
          const file = await new Promise((resolve, reject) => child.file(resolve, reject));
          add(root, path, file);
        }
      }
    }
  }
  await walk(entry, '');
  return root;
}

export async function folderManifest(root, signal, send, progress) {
  const items = [];
  let offset = 0;
  for (const {path, file} of root.items) {
    signal.throwIfAborted();
    if (!file) items.push({Path: path, Folder: true});
    else {
      if (file.size > 2 ** 40) throw new Error(t('文件超过 1 TiB。'));
      const blocks = await send(file, n => progress(offset + n));
      items.push({Path: path, Size: file.size, Blocks: blocks});
      offset += file.size;
    }
  }
  return {Items: items};
}
