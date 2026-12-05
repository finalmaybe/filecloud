export class TrashSelection {
  ids = new Set();
  visible = [];
  anchor = null;

  show(visible) {
    this.visible = visible;
    const shown = new Set(visible);
    for (const id of this.ids) if (!shown.has(id)) this.ids.delete(id);
    if (!shown.has(this.anchor)) this.anchor = null;
  }

  all(on) {
    this.ids = new Set(on ? this.visible : []);
    this.anchor = null;
  }

  pick(id, range, additive, checkbox) {
    if (range && this.anchor !== null) {
      const a = this.visible.indexOf(this.anchor), b = this.visible.indexOf(id);
      if (!additive) this.ids.clear();
      for (const item of this.visible.slice(Math.min(a, b), Math.max(a, b) + 1)) this.ids.add(item);
      return;
    }
    this.anchor = id;
    if (!additive && (range || !checkbox)) this.ids.clear();
    if (!range && (additive || checkbox) && this.ids.has(id)) this.ids.delete(id);
    else this.ids.add(id);
  }
}

// Refresh after filtering or redrawing rows. Keep IDs (not DOM nodes) across a redraw.
export function bindTrashSelection(list, all, changed) {
  const selection = new TrashSelection();
  let checks = [];
  function paint() {
    for (const check of checks) check.checked = selection.ids.has(check.value);
    const count = selection.ids.size, total = selection.visible.length;
    all.disabled = total === 0;
    all.checked = total > 0 && count === total;
    all.indeterminate = count > 0 && count < total;
    changed([...selection.ids]);
  }
  function refresh() {
    checks = [...list.querySelectorAll('.trash-select')];
    selection.show(checks.filter(c => !c.closest('[data-trash-row]').hidden).map(c => c.value));
    paint();
  }
  all.addEventListener('change', () => { selection.all(all.checked); paint(); });
  list.addEventListener('click', event => {
    const target = event.target;
    if (target.closest('dialog, details') || event.button !== 0 || event.altKey) return;
    const row = target.closest('[data-trash-row]');
    if (!row || row.hidden) return;
    const check = row.querySelector('.trash-select');
    const modified = event.shiftKey || event.ctrlKey || event.metaKey;
    // A plain click on the Web filename still opens its restore dialog. Modified
    // clicks select instead. Menu and explicit action buttons keep their own behavior.
    if (target.closest('button,a,input') && target !== check && !target.closest('[data-trash-name]')) return;
    selection.pick(check.value, event.shiftKey, event.ctrlKey || event.metaKey, target === check);
    paint();
    if (target !== check && modified) {
      event.preventDefault();
      event.stopPropagation();
      check.focus({preventScroll: true});
    } else if (target !== check && !target.closest('button') && !row.hasAttribute('tabindex')) {
      check.focus({preventScroll: true});
    }
  }, true);
  function shortcut(event) {
    if ((!event.ctrlKey && !event.metaKey) || event.shiftKey || event.altKey || event.key.toLowerCase() !== 'a') return;
    if (event.target.closest('dialog, details, textarea, input:not([type=checkbox]), [contenteditable=true]')) return;
    event.preventDefault();
    selection.all(true);
    paint();
  }
  list.addEventListener('keydown', shortcut);
  all.addEventListener('keydown', shortcut);
  return refresh;
}
