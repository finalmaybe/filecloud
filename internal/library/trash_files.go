package library

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

const maxTrashFilePaths = 1000

type trashFilesRequest struct {
	CommitID string          `json:"CommitId"`
	Paths    json.RawMessage // Bound the list before decoding excess strings.
}

func (q trashFilesRequest) filePaths() ([]string, error) {
	if !object.ValidID(q.CommitID) {
		return nil, ErrInvalidPath
	}
	dec := json.NewDecoder(bytes.NewReader(q.Paths))
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return nil, ErrInvalidPath
	}
	seen := make(map[string]struct{})
	var paths []string
	for dec.More() {
		if len(paths) == maxTrashFilePaths {
			return nil, object.ErrPayloadTooLarge
		}
		var p string
		if err := dec.Decode(&p); err != nil {
			return nil, ErrInvalidPath
		}
		if _, duplicate := seen[p]; duplicate || p == "." || !object.ValidPath(p) {
			return nil, ErrInvalidPath
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil, ErrInvalidPath
	}
	return paths, nil
}

func (c *Catalog) trashFiles(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	var q trashFilesRequest
	// A 1024-byte protocol path can expand to 6144 bytes in JSON.
	if !h.uploadJSON(w, r, 8<<20, &q) {
		return
	}
	paths, err := q.filePaths()
	if err != nil {
		h.writeFileActionError(w, err)
		return
	}
	commit, err := c.editTrashFiles(r.Context(), owner, lib, q.CommitID, paths)
	h.writeFileActionResult(w, commit, err)
}

func (c *Catalog) editTrashFiles(ctx context.Context, owner, lib, commit string, paths []string) (string, error) {
	ctx, done, err := c.admitWebChange(ctx, owner, lib)
	if err != nil {
		return "", err
	}
	defer done()
	tree, err := c.fileEditTree(ctx, owner, lib, commit)
	if err != nil {
		return "", err
	}
	root := object.DirectoryEntry{ID: tree.root}
	removed := make([]storage.TrashEntry, 0, len(paths))
	stamp := c.core.now().UTC().Format(time.RFC3339)
	if err := tree.removeSelectedFiles(ctx, &root, ".", paths, stamp, &removed); err != nil {
		return "", err
	}
	return c.publishFileDeletion(ctx, tree, root.ID, removed)
}

// Rebuild each affected directory once from the original snapshot, including shared ancestors.
func (t DAVTree) removeSelectedFiles(ctx context.Context, parent *object.DirectoryEntry, prefix string, paths []string, stamp string, removed *[]storage.TrashEntry) error {
	dir, err := t.Directory(ctx, parent.ID)
	if err != nil {
		return err
	}
	type target struct {
		selected bool
		children []string
	}
	targets := make(map[string]target)
	for _, p := range paths {
		name, child, nested := strings.Cut(p, "/")
		item := targets[name]
		if nested {
			item.children = append(item.children, child)
		} else {
			item.selected = true
		}
		targets[name] = item
	}
	rest := dir.Entries[:0]
	for _, e := range dir.Entries {
		if item, ok := targets[e.Name]; ok {
			delete(targets, e.Name)
			p := path.Join(prefix, e.Name)
			if item.selected && e.Type != "File" {
				return ErrInvalidPath
			}
			if len(item.children) > 0 {
				if e.Type != "Directory" {
					return storage.ErrLibraryNotFound
				}
				if err := t.removeSelectedFiles(ctx, &e, p, item.children, stamp, removed); err != nil {
					return err
				}
			}
			if item.selected {
				*removed = append(*removed, storage.TrashEntry{Path: p, Source: *t.Library.HeadCommitID, Kind: e.Type, Entry: e})
				parent.ModifiedAt = stamp
				continue
			}
		}
		rest = append(rest, e)
	}
	if len(targets) != 0 {
		return storage.ErrLibraryNotFound
	}
	dir.Entries = rest
	parent.ID, err = t.putDirectory(ctx, dir)
	return err
}
