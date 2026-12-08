// Only visible, unknown folder rows compete for a traversal slot. A row owns
// its result: switching pages never reuses a callback for another snapshot.
export function visibleFolderSizes() {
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
        let size;
        try { size = await read(); } catch { /* Show unavailable, never zero. */ }
        if (row.isConnected) show(typeof size === 'string' && /^\d+$/.test(size) ? size : undefined);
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
