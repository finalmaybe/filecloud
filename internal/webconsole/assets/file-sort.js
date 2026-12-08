import {t} from './i18n.js';

export function bindFileSort(header, order, change) {
  const columns = Array.from(header.querySelectorAll('[data-sort]'), cell => {
    const label = cell.textContent;
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'file-sort';
    const arrow = document.createElement('span');
    arrow.setAttribute('aria-hidden', 'true');
    button.append(label, arrow);
    cell.replaceChildren(button);
    return {cell, key: cell.dataset.sort, label, button, arrow};
  });

  function show(order) {
    for (const {cell, key, label, button, arrow} of columns) {
      const descending = order === '-' + key;
      const active = descending || order === key;
      let next = key === 'name' ? key : '-' + key;
      if (active) next = descending ? key : '-' + key;

      arrow.hidden = !active;
      arrow.textContent = descending ? '↓' : '↑';
      if (cell.tagName === 'TH') {
        if (active) cell.setAttribute('aria-sort', descending ? 'descending' : 'ascending');
        else cell.removeAttribute('aria-sort');
      } else if (active) {
        button.setAttribute('aria-label', t(descending ? '%s，降序' : '%s，升序', label));
      } else {
        button.removeAttribute('aria-label');
      }
      button.title = t(next.startsWith('-') ? '按%s降序排列' : '按%s升序排列', label);
      button.onclick = () => {
        show(next);
        change(next);
      };
    }
  }
  show(order);
}
