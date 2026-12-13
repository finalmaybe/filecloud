export function enableSheetTabs(body) {
  const bar = body.querySelector('.sheet-bar');
  if (!bar) return;
  const tabs = [...bar.querySelectorAll('[role="tab"]')];
  // Desktop builds the preview before attaching it and can show two workbooks side by side.
  const panels = tabs.map(tab => body.querySelector(`#${tab.getAttribute('aria-controls')}`));
  const previous = bar.querySelector('.sheet-prev');
  const next = bar.querySelector('.sheet-next');
  const last = tabs.length - 1;
  let current = 0;

  function select(index, focus = true) {
    current = index;
    tabs.forEach((tab, i) => {
      tab.setAttribute('aria-selected', String(i === index));
      tab.tabIndex = i === index ? 0 : -1;
      panels[i].hidden = i !== index;
    });
    previous.disabled = index === 0;
    next.disabled = index === last;
    if (focus) {
      tabs[index].focus({preventScroll: true});
      tabs[index].scrollIntoView({block: 'nearest', inline: 'nearest'});
    }
  }

  tabs.forEach((tab, index) => {
    tab.onclick = () => select(index);
    tab.onkeydown = event => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      const target = {
        ArrowLeft: index === 0 ? last : index - 1,
        ArrowRight: index === last ? 0 : index + 1,
        Home: 0, End: last,
      }[event.key];
      if (target === undefined) return;
      event.preventDefault();
      select(target);
    };
  });
  previous.onclick = () => select(current - 1);
  next.onclick = () => select(current + 1);
  select(0, false);
  bar.hidden = false;
}
