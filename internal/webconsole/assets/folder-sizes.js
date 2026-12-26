export function visibleFolderSizes() {
  const queue = visibleItems();
  return {reset: queue.reset, watch(row, read, show) {
    queue.watch(row, read, size => show(typeof size === 'string' && /^\d+$/.test(size) ? size : undefined));
  }};
}

// Only visible rows compete for a traversal slot. Each owns its result.
export function visibleItems() {
  const jobs = new WeakMap(), visible = new Set();
  let busy = false;
  const observer = new IntersectionObserver(entries => {
    for (const {target, isIntersecting} of entries) {
      if (isIntersecting && jobs.has(target)) visible.add(target);
      else visible.delete(target);
    }
    void drain();
  });

  async function drain() {
    if (busy) return;
    busy = true;
    try {
      for (const row of visible) {
        visible.delete(row);
        observer.unobserve(row);
        const {read, show} = jobs.get(row);
        jobs.delete(row);
        if (!row.isConnected) continue;
        let value;
        try { value = await read(); } catch { /* Show the row's fallback. */ }
        if (row.isConnected) show(value);
      }
    } finally {
      busy = false;
    }
  }

  return {
    watch(row, read, show) {
      jobs.set(row, {read, show});
      observer.observe(row);
    },
    reset() {
      observer.takeRecords();
      observer.disconnect();
      visible.clear();
    },
  };
}
