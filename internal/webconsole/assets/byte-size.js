import {t} from './i18n.js';

export function setByteSize(cell, bytes) {
  cell.title = t('%s 字节', bytes);
  cell.textContent = formatBytes(bytes);
}

export function formatBytes(bytes) {
  let n = Number(bytes);
  for (const unit of ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB', 'EiB', 'ZiB']) {
    if (n < 1024) return `${Number(n.toFixed(1))} ${unit}`;
    n /= 1024;
  }
  return `${bytes} B`;
}
