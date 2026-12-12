package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
)

// Cache only successful block reads, not directory walks, file layouts or failed
// lookups. The caller still opens the scoped block and checks its expected size.
type blockVerificationCache struct {
	mu    sync.Mutex
	slots [4096]verifiedBlock
}

type verifiedBlock struct {
	path  string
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
	// A single slot per prefix makes colliding blocks evict each other on
	// every sequential validation of the same snapshot.
	prefix, _ := strconv.ParseUint(id[:3], 16, 12)
	start := prefix &^ 3
	bucket := c.slots[start : start+4]
	before, cacheable := fileBlockStamp(f)
	if cacheable {
		c.mu.Lock()
		for _, hit := range bucket {
			if hit.path == f.Name() && hit.stamp == before && size == before.size && time.Now().Before(hit.until) {
				c.mu.Unlock()
				return ctx.Err()
			}
		}
		c.mu.Unlock()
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
			c.mu.Lock()
			victim := 0
			for i, entry := range bucket {
				if entry.path == f.Name() {
					victim = i
					break
				}
				if entry.until.Before(bucket[victim].until) {
					victim = i
				}
			}
			bucket[victim] = verifiedBlock{path: f.Name(), stamp: after, until: time.Now().Add(5 * time.Minute)}
			c.mu.Unlock()
		}
	}
	return nil
}
