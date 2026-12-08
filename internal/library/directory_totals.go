package library

import (
	"context"
	"errors"
	"sync"
)

const maxDirectoryTotals = 4096

type directoryKey struct{ owner, library, id string }

// Only complete, immutable totals enter the bounded FIFO. A deferred listing
// reads ready values only; it never joins a walk already in progress.
type directoryTotalsCache struct {
	mu      sync.Mutex
	ready   map[directoryKey]entryTotals
	order   []directoryKey
	next    int
	pending map[directoryKey]*directoryWalk
}

type directoryWalk struct {
	done chan struct{}
	size entryTotals
	err  error
}

func (c *directoryTotalsCache) lookup(key directoryKey) (entryTotals, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	size, ok := c.ready[key]
	return size, ok
}

func (c *directoryTotalsCache) measure(ctx context.Context, key directoryKey, walk func() (entryTotals, error)) (entryTotals, error) {
	for {
		c.mu.Lock()
		if size, ok := c.ready[key]; ok {
			c.mu.Unlock()
			return size, nil
		}
		if call := c.pending[key]; call != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return entryTotals{}, ctx.Err()
			case <-call.done:
				// Another browser leaving the page must not cancel our walk.
				if ctx.Err() == nil && (errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded)) {
					continue
				}
				return call.size, call.err
			}
		}
		if c.pending == nil {
			c.pending = make(map[directoryKey]*directoryWalk)
			c.ready = make(map[directoryKey]entryTotals)
		}
		call := &directoryWalk{done: make(chan struct{})}
		c.pending[key] = call
		c.mu.Unlock()

		call.size, call.err = walk()
		c.mu.Lock()
		if call.err == nil {
			if len(c.order) < maxDirectoryTotals {
				c.order = append(c.order, key)
			} else {
				delete(c.ready, c.order[c.next])
				c.order[c.next] = key
				c.next = (c.next + 1) % maxDirectoryTotals
			}
			c.ready[key] = call.size
		}
		delete(c.pending, key)
		close(call.done)
		c.mu.Unlock()
		return call.size, call.err
	}
}
