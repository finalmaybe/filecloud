import {t} from './i18n.js';

const browserKinds = [['image', '图片'], ['pdf', 'PDF'], ['document', '文档'], ['spreadsheet', '表格'], ['video', '视频'], ['archive', '压缩包']];

export function fileFilters(refresh, defaultKind = 'file', kinds = browserKinds) {
  const type = document.createElement('select');
  type.setAttribute('aria-label', t('搜索类型'));
  for (const [value, label] of [['file', '文件'], ['all', '文件和文件夹'], ['directory', '文件夹'], ...kinds]) {
    type.add(new Option(t(label), value));
  }
  const date = document.createElement('input');
  date.type = 'date';
  const since = document.createElement('label');
  since.append(t('修改时间自'), date);
  const clear = document.createElement('button');
  clear.type = 'button';
  clear.textContent = t('清除筛选');
  const controls = document.createElement('div');
  controls.className = 'file-filters';
  controls.append(type, since, clear);
  function reset() {
    type.value = defaultKind;
    date.value = '';
    clear.disabled = true;
  }
  reset();
  clear.onclick = () => {
    reset();
    type.focus();
    refresh();
  };
  type.onchange = date.onchange = () => {
    clear.disabled = type.value === defaultKind && !date.value;
    refresh();
  };
  return {controls, type, reset, since: () => date.value ? new Date(date.value + 'T00:00:00').toISOString() : ''};
}
