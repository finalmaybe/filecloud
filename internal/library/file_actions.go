package library

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

// A selection always refers to direct children of one directory in one snapshot.
// All includes entries beyond the pages the browser has already loaded.
type fileSelection struct {
	CommitID      string `json:"CommitId"`
	Directory     string
	Names, Except []string
	All           bool
}

func (s fileSelection) split(dir object.Directory) (selected, rest []object.DirectoryEntry, err error) {
	names := s.Names
	if s.All {
		if len(names) != 0 {
			return nil, nil, ErrInvalidPath
		}
		names = s.Except
	} else if len(names) == 0 || len(s.Except) != 0 {
		return nil, nil, ErrInvalidPath
	}
	if len(names) > object.MaxDirectoryEntries {
		return nil, nil, object.ErrPayloadTooLarge
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		if !validUploadName(s.Directory, name) || set[name] {
			return nil, nil, ErrInvalidPath
		}
		set[name] = true
	}
	for _, item := range dir.Entries {
		if set[item.Name] != s.All {
			selected = append(selected, item)
		} else {
			rest = append(rest, item)
		}
		delete(set, item.Name)
	}
	if len(set) != 0 {
		return nil, nil, storage.ErrLibraryNotFound
	}
	if len(selected) == 0 {
		return nil, nil, ErrInvalidPath
	}
	return selected, rest, nil
}

type fileAction struct {
	fileSelection
	Action, Name, Destination string
	KeepBoth                  bool
}

func (c *Catalog) changeFiles(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	var q fileAction
	if !h.uploadJSON(w, r, 2<<20, &q) {
		return
	}
	if !object.ValidPath(q.Directory) || !q.valid() {
		h.invalid(w)
		return
	}
	commit, err := c.editFiles(r.Context(), owner, lib, q)
	h.writeFileActionResult(w, commit, err)
}

func (h *handler) writeFileActionResult(w http.ResponseWriter, commit string, err error) {
	if err != nil {
		h.writeFileActionError(w, err)
		return
	}
	h.writeJSON(w, http.StatusOK, struct {
		RetCode  int
		Message  string
		CommitID string `json:"CommitId"`
	}{0, "success", commit})
}

func (c *Catalog) admitWebChange(ctx context.Context, owner, lib string) (context.Context, func(), error) {
	h := c.core
	release, ok := h.headLimiter.tryAcquire(owner, lib)
	if !ok {
		return ctx, nil, ErrHistoryBusy
	}
	done := h.store.UseLibrary(owner, lib)
	ctx, cancel := context.WithTimeout(ctx, h.headValidation.RequestTimeout)
	return ctx, func() { cancel(); done(); release() }, nil
}

func (q fileAction) valid() bool {
	if !object.ValidID(q.CommitID) && !(q.Action == "mkdir" && q.CommitID == "" && q.Directory == ".") {
		return false
	}
	switch q.Action {
	case "mkdir", "rename":
		return validUploadName(q.Directory, q.Name) && q.Destination == "" && !q.All && !q.KeepBoth && len(q.Except) == 0 &&
			(q.Action == "mkdir" && len(q.Names) == 0 || q.Action == "rename" && len(q.Names) == 1 && q.Names[0] != q.Name)
	case "move", "copy":
		return q.Name == "" && object.ValidPath(q.Destination) && (q.Action == "copy" || q.Destination != q.Directory)
	case "delete":
		return q.Name == "" && q.Destination == "" && !q.KeepBoth
	}
	return false
}

func (h *handler) writeFileActionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrHeadConflict):
		h.writeError(w, http.StatusPreconditionFailed, 3002, "library changed")
	case errors.Is(err, storage.ErrDAVLocked):
		h.writeDAVLocked(w)
	case errors.Is(err, ErrDAVConflict):
		h.writeError(w, http.StatusConflict, 3000, "name already in use")
	case errors.Is(err, errInvalidSnapshot):
		h.invalid(w)
	case errors.Is(err, object.ErrPayloadTooLarge):
		h.writeError(w, http.StatusRequestEntityTooLarge, 3005, "file selection too large")
	default:
		h.writeBrowseError(w, err)
	}
}

func (c *Catalog) fileEditTree(ctx context.Context, owner, lib, commit string) (DAVTree, error) {
	tree, err := c.DAVTree(ctx, owner, lib)
	if err != nil {
		return DAVTree{}, err
	}
	head := tree.Library.HeadCommitID
	if head == nil && commit != "" || head != nil && *head != commit {
		return DAVTree{}, storage.ErrHeadConflict
	}
	return tree, nil
}

func (c *Catalog) editFiles(ctx context.Context, owner, lib string, q fileAction) (string, error) {
	ctx, done, err := c.admitWebChange(ctx, owner, lib)
	if err != nil {
		return "", err
	}
	defer done()
	tree, err := c.fileEditTree(ctx, owner, lib, q.CommitID)
	if err != nil {
		return "", err
	}
	parent, dir, err := tree.listDirectory(ctx, q.Directory)
	if err != nil {
		return "", err
	}
	var selected, rest []object.DirectoryEntry
	if q.Action != "mkdir" {
		selected, rest, err = q.split(dir)
		if err != nil {
			return "", err
		}
	}
	var change storage.HeadChange
	var message string
	switch q.Action {
	case "mkdir":
		message = "新建文件夹"
		id, err := tree.put(ctx, "directories", object.Directory{}.Bytes())
		if err != nil {
			return "", err
		}
		dir.Entries = append(dir.Entries, object.DirectoryEntry{Name: q.Name, Type: "Directory", ID: id, ModifiedAt: c.core.now().UTC().Format(time.RFC3339)})
	case "rename":
		message = "重命名"
		change.Unlinked = []string{path.Join(q.Directory, selected[0].Name)}
		selected[0].Name = q.Name
		dir.Entries = append(rest, selected[0])
	case "delete":
		removed := make([]storage.TrashEntry, 0, len(selected))
		for _, e := range selected {
			removed = append(removed, storage.TrashEntry{Path: path.Join(q.Directory, e.Name), Source: q.CommitID, Kind: e.Type, Entry: e})
		}
		dir.Entries = rest
		root, err := tree.writeDirectory(ctx, q.Directory, parent, dir)
		if err != nil {
			return "", err
		}
		return c.publishFileDeletion(ctx, tree, root, removed)
	case "move", "copy":
		message = "复制"
		for _, e := range selected {
			p := path.Join(q.Directory, e.Name)
			if q.Action == "move" {
				change.Unlinked = append(change.Unlinked, p)
			}
			if e.Type == "Directory" && (p == q.Destination || strings.HasPrefix(q.Destination, p+"/")) {
				return "", ErrInvalidPath
			}
		}
		if q.Action == "move" {
			message = "移动"
			dir.Entries = rest
			tree.root, err = tree.writeDirectory(ctx, q.Directory, parent, dir)
			if err != nil {
				return "", err
			}
		}
		// Resolve against the candidate, not the original root: the destination
		// may itself contain the source directory or be one of its children.
		q.Directory = q.Destination
		parent, dir, err = tree.listDirectory(ctx, q.Directory)
		if err != nil {
			return "", err
		}
		if len(dir.Entries)+len(selected) > object.MaxDirectoryEntries {
			return "", object.ErrPayloadTooLarge
		}
		if q.KeepBoth {
			d := indexUploadDirectory(tree, q.Directory, dir)
			if err := d.numberConflicts(selected); err != nil {
				return "", err
			}
		}
		dir.Entries = append(dir.Entries, selected...)
	}
	root, err := tree.writeDirectory(ctx, q.Directory, parent, dir)
	if err != nil {
		return "", err
	}
	return c.publishWebRoot(ctx, owner, tree.Library, root, message, change)
}

func (c *Catalog) publishFileDeletion(ctx context.Context, tree DAVTree, root string, removed []storage.TrashEntry) (string, error) {
	owner, lib := tree.Library.OwnerUserID, tree.Library.ID
	if err := c.archiveRemovedHistory(ctx, owner, lib, *tree.Library.HeadCommitID, removed); err != nil {
		return "", err
	}
	return c.publishWebRoot(ctx, owner, tree.Library, root, "移入回收站", storage.HeadChange{Removed: removed})
}

func (t DAVTree) listDirectory(ctx context.Context, p string) (object.DirectoryEntry, object.Directory, error) {
	e, err := t.Entry(ctx, p)
	if err == nil && e.Type != "Directory" {
		err = storage.ErrLibraryNotFound
	}
	if err != nil {
		return e, object.Directory{}, err
	}
	dir, err := t.Directory(ctx, e.ID)
	return e, dir, err
}

// Each edited directory is encoded once, even when the selection spans many pages.
func (t DAVTree) writeDirectory(ctx context.Context, p string, parent object.DirectoryEntry, dir object.Directory) (string, error) {
	id, err := t.putDirectory(ctx, dir)
	if err != nil || p == "." {
		return id, err
	}
	parent.ID = id
	parent.ModifiedAt = t.c.core.now().UTC().Format(time.RFC3339)
	return t.patch(ctx, t.root, p, parent)
}

func (t DAVTree) putDirectory(ctx context.Context, dir object.Directory) (string, error) {
	slices.SortFunc(dir.Entries, func(a, b object.DirectoryEntry) int { return strings.Compare(a.Name, b.Name) })
	data, err := dir.CanonicalBytes()
	if errors.Is(err, object.ErrPayloadTooLarge) || len(data) > object.MaxDirectoryObjectSize {
		return "", object.ErrPayloadTooLarge
	}
	if err != nil {
		// All names have been validated individually; the set can still collide by case.
		return "", ErrDAVConflict
	}
	return t.put(ctx, "directories", data)
}

// Reserve original names first, so numbering "a" doesn't displace an incoming "a (1)".
func (d uploadDirectory) numberConflicts(entries []object.DirectoryEntry) error {
	var conflicts []int
	for i, e := range entries {
		key := d.fold.String(e.Name)
		if _, exists := d.byName[key]; exists {
			conflicts = append(conflicts, i)
		} else {
			d.byName[key] = e
		}
	}
	for _, i := range conflicts {
		e := &entries[i]
		e.Name = d.copyName(e.Name, e.Type == "Directory")
		if e.Name == "" {
			return ErrInvalidPath
		}
		d.byName[d.fold.String(e.Name)] = *e
	}
	return nil
}
