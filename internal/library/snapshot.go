package library

import (
	"cmp"
	"context"
	"errors"
	"io"
	"math/big"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

var ErrInvalidPath = errors.New("invalid snapshot path")

const directoryPageSize = 50

type Snapshot struct {
	LibraryID, CommitID, Path, Parent, Kind, ID, ModifiedAt string
	Size                                                    int64
	Blocks                                                  int
	Entries                                                 []SnapshotEntry
	Next, Total                                             int
}

type SnapshotEntry struct {
	Name, Type, ModifiedAt string
	Size                   string // Logical bytes, including all descendants for a directory.
}

// Snapshot resolves from a verified published root; callers cannot select object IDs or disk paths.
func (c *Catalog) Snapshot(ctx context.Context, owner, lib, commit, filePath string, offset int) (Snapshot, error) {
	return c.snapshot(ctx, owner, lib, directoryQuery{commit: commit, path: filePath, offset: offset}, true)
}

func (c *Catalog) snapshot(ctx context.Context, owner, lib string, q directoryQuery, directorySizes bool) (Snapshot, error) {
	filePath, offset := q.path, q.offset
	v := Snapshot{LibraryID: lib, CommitID: q.commit, Path: filePath, Parent: path.Dir(filePath)}
	if !object.ValidPath(filePath) || offset < 0 {
		return v, ErrInvalidPath
	}
	ctx, done, err := c.admit(ctx, owner)
	if err != nil {
		return v, err
	}
	defer done()
	if v.CommitID == "" {
		item, err := c.core.store.GetLibrary(ctx, owner, lib)
		if err != nil {
			return v, err
		}
		if item.HeadCommitID == nil {
			if filePath != "." {
				return v, storage.ErrLibraryNotFound
			}
			if offset != 0 {
				return v, ErrInvalidPage
			}
			v.Kind = "Directory"
			v.Entries = []SnapshotEntry{}
			return v, nil
		}
		v.CommitID = *item.HeadCommitID
	}
	entry, err := c.publishedEntry(ctx, owner, lib, v.CommitID, filePath)
	if err != nil {
		return v, err
	}
	if entry.Type == "" {
		return v, storage.ErrLibraryNotFound
	}
	v.Kind, v.ID, v.ModifiedAt = entry.Type, entry.ID, entry.ModifiedAt
	if v.Kind == "File" {
		if offset != 0 {
			return v, ErrInvalidPage
		}
		f, err := c.openEntryFile(ctx, owner, lib, entry)
		if err != nil {
			return v, err
		}
		v.Size, v.Blocks = f.Size, len(f.Blocks)
		return v, nil
	}
	d, err := c.directory(ctx, owner, lib, v.ID)
	if err != nil {
		return v, err
	}
	if q.foldersOnly {
		d.Entries = slices.DeleteFunc(d.Entries, func(e object.DirectoryEntry) bool { return e.Type != "Directory" })
	}
	v.Total = len(d.Entries)
	if offset > len(d.Entries) {
		return v, ErrInvalidPage
	}
	end := min(offset+directoryPageSize, len(d.Entries))
	if end < len(d.Entries) {
		v.Next = end
	}
	desc := strings.HasPrefix(q.sort, "-")
	switch q.sort {
	case "size", "-size":
		entries, err := c.entriesBySize(ctx, directoryKey{owner, lib, v.ID}, d.Entries, q.foldersOnly)
		if err != nil {
			return v, err
		}
		v.Entries = orderedPage(entries, offset, end, desc)
		return v, nil
	case "modified", "-modified":
		// Verified timestamps are fixed-width UTC; entries start in name order.
		slices.SortStableFunc(d.Entries, func(a, b object.DirectoryEntry) int {
			return strings.Compare(a.ModifiedAt, b.ModifiedAt)
		})
	}
	v.Entries, err = c.snapshotEntries(ctx, owner, lib, orderedPage(d.Entries, offset, end, desc), directorySizes)
	return v, err
}

func orderedPage[T any](items []T, start, end int, desc bool) []T {
	if !desc {
		return items[start:end]
	}
	page := slices.Clone(items[len(items)-end : len(items)-start])
	slices.Reverse(page)
	return page
}

type sizeSortedDirectory struct {
	key         directoryKey
	foldersOnly bool
	entries     []SnapshotEntry
}

func (c *Catalog) entriesBySize(ctx context.Context, key directoryKey, entries []object.DirectoryEntry, foldersOnly bool) ([]SnapshotEntry, error) {
	if cached := c.sizeOrder.Load(); cached != nil && cached.key == key && cached.foldersOnly == foldersOnly {
		return cached.entries, nil
	}
	rows, err := c.snapshotEntries(ctx, key.owner, key.library, entries, true)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(rows, func(a, b SnapshotEntry) int {
		// Canonical unsigned decimals: compare digit count before digits, without rounding.
		return cmp.Or(cmp.Compare(len(a.Size), len(b.Size)), strings.Compare(a.Size, b.Size))
	})
	// Keep only the last multi-page size order, so scrolling does not reread every file.
	if len(rows) > directoryPageSize {
		c.sizeOrder.Store(&sizeSortedDirectory{key: key, entries: rows, foldersOnly: foldersOnly})
	}
	return rows, nil
}

func (c *Catalog) snapshotEntries(ctx context.Context, owner, lib string, entries []object.DirectoryEntry, directorySizes bool) ([]SnapshotEntry, error) {
	rows := make([]SnapshotEntry, 0, len(entries))
	sizes := make(map[string]entryTotals)
	for _, entry := range entries {
		item := SnapshotEntry{Name: entry.Name, Type: entry.Type, ModifiedAt: entry.ModifiedAt}
		if entry.Type == "Directory" && !directorySizes {
			if size, ok := c.totals.lookup(directoryKey{owner, lib, entry.ID}); ok {
				item.Size = size.bytes.String()
			}
		} else {
			size, err := c.measureEntry(ctx, owner, lib, entry, sizes)
			if err != nil {
				return nil, err
			}
			item.Size = size.bytes.String()
		}
		rows = append(rows, item)
	}
	return rows, nil
}

// Shared objects need only one read per page, but contribute once for each path.
type entryTotals struct{ bytes, items *big.Int }

func (c *Catalog) measureEntry(ctx context.Context, owner, lib string, entry object.DirectoryEntry, sizes map[string]entryTotals) (entryTotals, error) {
	if err := ctx.Err(); err != nil {
		return entryTotals{}, err
	}
	if size, ok := sizes[entry.ID]; ok {
		return size, nil
	}
	var size entryTotals
	if entry.Type == "File" {
		file, err := c.openEntryFile(ctx, owner, lib, entry)
		if err != nil {
			return entryTotals{}, err
		}
		size = entryTotals{big.NewInt(file.Size), big.NewInt(1)}
	} else {
		var err error
		key := directoryKey{owner, lib, entry.ID}
		size, err = c.totals.measure(ctx, key, func() (entryTotals, error) {
			return c.sumDirectory(ctx, key, sizes)
		})
		if err != nil {
			return entryTotals{}, err
		}
	}
	sizes[entry.ID] = size
	return size, nil
}

func (c *Catalog) sumDirectory(ctx context.Context, key directoryKey, sizes map[string]entryTotals) (entryTotals, error) {
	dir, err := c.directory(ctx, key.owner, key.library, key.id)
	if err != nil {
		return entryTotals{}, err
	}
	sum := entryTotals{new(big.Int), big.NewInt(1)}
	for _, child := range dir.Entries {
		part, err := c.measureEntry(ctx, key.owner, key.library, child, sizes)
		if err != nil {
			return entryTotals{}, err
		}
		sum.bytes.Add(sum.bytes, part.bytes)
		sum.items.Add(sum.items, part.items)
	}
	return sum, nil
}

func (c *Catalog) publishedEntry(ctx context.Context, owner, lib, commit, filePath string) (object.DirectoryEntry, error) {
	detail, err := c.core.historyDetail(ctx, owner, lib, commit)
	if err != nil {
		return object.DirectoryEntry{}, err
	}
	return c.pathEntry(ctx, owner, lib, detail.Root, filePath)
}

// pathEntry returns a zero entry when the path did not exist in this root.
func (c *Catalog) pathEntry(ctx context.Context, owner, lib, root, path string) (object.DirectoryEntry, error) {
	return c.walkPath(ctx, owner, lib, root, path, nil)
}

func (c *Catalog) walkPath(ctx context.Context, owner, lib, root, path string, visit func(dirID string, index int)) (object.DirectoryEntry, error) {
	entry := object.DirectoryEntry{Type: "Directory", ID: root}
	if path == "." {
		return entry, nil
	}
	for name := range strings.SplitSeq(path, "/") {
		if entry.Type != "Directory" {
			return object.DirectoryEntry{}, nil
		}
		d, err := c.directory(ctx, owner, lib, entry.ID)
		if err != nil {
			return object.DirectoryEntry{}, err
		}
		i := sort.Search(len(d.Entries), func(i int) bool { return d.Entries[i].Name >= name })
		if i == len(d.Entries) || d.Entries[i].Name != name {
			return object.DirectoryEntry{}, nil
		}
		if visit != nil {
			visit(entry.ID, i)
		}
		entry = d.Entries[i]
	}
	return entry, nil
}

func (c *Catalog) directory(ctx context.Context, owner, lib, id string) (object.Directory, error) {
	if err := ctx.Err(); err != nil {
		return object.Directory{}, err
	}
	data, err := c.metadata(ctx, owner, lib, "directories", id, object.MaxDirectoryObjectSize)
	if err != nil {
		return object.Directory{}, err
	}
	d, err := object.VerifyDirectory(data, id)
	if err != nil {
		return object.Directory{}, errHistoryCorrupt
	}
	return d, nil
}

func (c *Catalog) metadata(ctx context.Context, owner, lib, kind, id string, maxSize int64) ([]byte, error) {
	f, n, err := c.core.store.GetObject(ctx, owner, lib, kind, id)
	if errors.Is(err, storage.ErrObjectNotFound) {
		return nil, errHistoryCorrupt
	}
	if err != nil {
		return nil, errors.Join(errHistoryUnavailable, err)
	}
	defer f.Close()
	if n > maxSize {
		return nil, errHistoryCorrupt
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return nil, errors.Join(errHistoryUnavailable, err)
	}
	if int64(len(data)) != n {
		return nil, errHistoryCorrupt
	}
	return data, nil
}
