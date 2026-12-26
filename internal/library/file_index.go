package library

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/opslog"
	"github.com/mingming-cn/filecloud/internal/storage"
)

// StartFileIndexer backfills existing libraries and coalesces Head changes.
// Neither publication nor server startup waits for the scan.
func (c *Catalog) StartFileIndexer(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h := c.core
		ticker := time.NewTicker(_pageTokenLifetime)
		defer ticker.Stop()
		prune := true
		for ctx.Err() == nil {
			if prune {
				if err := h.store.PruneIndex(ctx, h.now().Add(-_pageTokenLifetime)); err != nil && ctx.Err() == nil {
					opslog.Error(h.logger, "serve", "", "prune_file_index", err)
				}
			}
			if err := c.refreshIndex(ctx); err != nil && ctx.Err() == nil {
				opslog.Error(h.logger, "serve", "", "refresh_file_index", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-h.store.IndexChanges():
				prune = false
			case <-ticker.C:
				prune = true
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (c *Catalog) refreshIndex(ctx context.Context) error {
	jobs, err := c.core.store.IndexJobs(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := c.indexLibrary(ctx, job)
		if errors.Is(err, storage.ErrHeadConflict) || errors.Is(err, storage.ErrLibraryNotFound) {
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *Catalog) indexLibrary(ctx context.Context, job storage.IndexJob) error {
	h := c.core
	done := h.store.UseLibrary(job.Owner, job.Library)
	defer done()
	commit, err := h.readHistoryCommit(ctx, job.Owner, job.Library, job.Head)
	if err != nil {
		return err
	}
	walk := indexWalk{catalog: c, job: job, sizes: make(map[string]int64)}
	if err := walk.diff(ctx, "", job.Root, commit.Root); err != nil {
		return err
	}
	return h.store.ApplyIndexChanges(ctx, job, commit.Root, walk.delta, h.now())
}

type indexWalk struct {
	catalog *Catalog
	job     storage.IndexJob
	sizes   map[string]int64
	delta   storage.IndexChange
}

// Directory objects are immutable and name-sorted. Only changed subtrees
// need to be visited, even if many other entries share the same file object.
func (w *indexWalk) diff(ctx context.Context, prefix, from, to string) error {
	if from == to {
		return nil
	}
	next, err := w.catalog.directory(ctx, w.job.Owner, w.job.Library, to)
	if err != nil {
		return err
	}
	var prev object.Directory
	if from != "" {
		prev, err = w.catalog.directory(ctx, w.job.Owner, w.job.Library, from)
		if errors.Is(err, errHistoryCorrupt) {
			// GC may have reclaimed the previous snapshot. Rebuild just this
			// subtree from the verified current directory without pinning history.
			w.delta.RemovedFolders = append(w.delta.RemovedFolders, prefix)
		} else if err != nil {
			return err
		}
	}
	old, current := prev.Entries, next.Entries
	for len(old) > 0 || len(current) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		var a, b object.DirectoryEntry
		if len(old) > 0 && (len(current) == 0 || old[0].Name <= current[0].Name) {
			a, old = old[0], old[1:]
		}
		if len(current) > 0 && (a.Name == "" || a.Name == current[0].Name) {
			b, current = current[0], current[1:]
		}
		if a == b {
			continue
		}
		name := b.Name
		if name == "" {
			name = a.Name
		}
		p := path.Join(prefix, name)
		if a.Type == "Directory" && b.Type != "Directory" {
			w.delta.RemovedFolders = append(w.delta.RemovedFolders, p)
		}
		if b.Type == "Directory" {
			prior := ""
			if a.Type == "Directory" {
				prior = a.ID
			}
			if err := w.diff(ctx, p, prior, b.ID); err != nil {
				return err
			}
			if a.Type == "Directory" && a.ModifiedAt == b.ModifiedAt {
				continue
			}
		}
		if a.Name != "" {
			w.delta.Removed = append(w.delta.Removed, p)
		}
		if b.Name != "" {
			if err := w.add(ctx, p, b); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *indexWalk) add(ctx context.Context, p string, entry object.DirectoryEntry) error {
	item := storage.IndexItem{Path: p, ModifiedAt: entry.ModifiedAt, Kind: "directory"}
	if entry.Type == "File" {
		size, ok := w.sizes[entry.ID]
		if !ok {
			file, err := w.catalog.openEntryFile(ctx, w.job.Owner, w.job.Library, entry)
			if err != nil {
				return err
			}
			size = file.Size
			w.sizes[entry.ID] = size
		}
		item.Kind, item.Size = indexedKind(entry.Name), size
	}
	w.delta.Added = append(w.delta.Added, item)
	return nil
}

// Match the file browser's file-icon.js categories. Albums only include the
// subset of image formats supported by the server's thumbnail decoder.
func indexedKind(name string) string {
	ext := path.Ext(name)
	if len(ext) == len(name) {
		return "other"
	}
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return "photo"
	case ".bmp", ".tif", ".tiff", ".heic", ".avif":
		return "image"
	case ".pdf":
		return "pdf"
	case ".md", ".txt", ".json", ".yaml", ".yml", ".log", ".xml", ".ini", ".toml":
		return "text"
	case ".zip", ".tar", ".gz", ".7z", ".rar", ".bz2", ".xz":
		return "archive"
	case ".doc", ".docx", ".odt", ".rtf":
		return "document"
	case ".xls", ".xlsx", ".ods", ".csv", ".tsv":
		return "spreadsheet"
	case ".ppt", ".pptx", ".odp":
		return "presentation"
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".go", ".py", ".rb", ".rs", ".java", ".kt", ".c", ".h", ".cc", ".cpp", ".hpp", ".cs", ".sh", ".bash", ".html", ".css", ".sql", ".php", ".swift", ".lua":
		return "code"
	case ".mp3", ".wav", ".flac", ".aac", ".m4a", ".ogg", ".opus":
		return "audio"
	case ".mp4", ".mov", ".webm", ".mkv", ".avi", ".m4v":
		return "video"
	}
	return "other"
}
