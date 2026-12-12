package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sync"
	"time"

	"github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
)

// Bound the number of stamps, not the number of bytes in the object store.
// Grow on demand and evict in insertion order without hash-prefix collisions.
const maxVerifiedBlocks = 32 * 1024

type blockVerificationCache struct {
	mu      sync.Mutex
	entries map[string]verifiedBlock
	order   []string
	next    int
}

type verifiedBlock struct {
	id    string
	stamp blockStamp
	until time.Time
}

type blockStamp struct {
	dev, ino     uint64
	size         int64
	mtime, ctime fscompat.Timespec
}

func fileBlockStamp(f *os.File) (blockStamp, bool) {
	var s fscompat.Stat_t
	if fscompat.Fstat(int(f.Fd()), &s) != nil || s.Ino == 0 || s.Ctim == (fscompat.Timespec{}) {
		return blockStamp{}, false
	}
	return blockStamp{uint64(s.Dev), s.Ino, s.Size, s.Mtim, s.Ctim}, true
}

func (c *blockVerificationCache) verify(ctx context.Context, f *os.File, id string, size int64) error {
	if size < 1 || size > object.MaxBlockSize {
		return errCorruptObject
	}
	before, cacheable := fileBlockStamp(f)
	if cacheable {
		c.mu.Lock()
		hit := c.entries[f.Name()]
		c.mu.Unlock()
		if hit.id == id && hit.stamp == before && size == before.size && time.Now().Before(hit.until) {
			return ctx.Err()
		}
	}
	hash := sha256.New()
	n, err := io.Copy(hash, contextReader{ctx: ctx, reader: f})
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(hash.Sum(nil)) != id {
		return errCorruptObject
	}
	if cacheable {
		after, ok := fileBlockStamp(f)
		// A successful hash still stands if a concurrent upload only renewed the
		// grace timestamp. Do not reuse that read across the metadata change.
		if ok && after == before {
			c.remember(f.Name(), verifiedBlock{id: id, stamp: after, until: time.Now().Add(5 * time.Minute)})
		}
	}
	return nil
}

func (c *blockVerificationCache) remember(path string, entry verifiedBlock) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]verifiedBlock)
	}
	if _, present := c.entries[path]; !present {
		if len(c.order) < maxVerifiedBlocks {
			c.order = append(c.order, path)
		} else {
			delete(c.entries, c.order[c.next])
			c.order[c.next] = path
			c.next = (c.next + 1) % maxVerifiedBlocks
		}
	}
	c.entries[path] = entry
}
