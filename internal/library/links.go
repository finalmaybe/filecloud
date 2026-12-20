package library

import (
	"context"
	"io"
	"mime"
	"net/http"
	"path"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

func (c *Catalog) fileMarks(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodPost {
		var q struct {
			Path     string
			Favorite *bool
		}
		if !h.uploadJSON(w, r, 16<<10, &q) {
			return
		}
		if !object.ValidPath(q.Path) || q.Path == "." {
			h.invalid(w)
			return
		}
		if q.Favorite == nil || *q.Favorite {
			tree, err := c.DAVTree(ctx, owner, lib)
			if err != nil {
				h.writeBrowseError(w, err)
				return
			}
			e, err := tree.Entry(ctx, q.Path)
			if err != nil || e.Type == "" {
				h.writeBrowseError(w, storage.ErrLibraryNotFound)
				return
			}
		}
		if err := h.store.MarkFile(ctx, owner, lib, q.Path, q.Favorite, h.now()); err != nil {
			h.internal(w, "save file mark", err)
			return
		}
		h.writeJSON(w, 200, struct{ RetCode int }{0})
		return
	}
	marks, err := h.store.FileMarks(ctx, owner, lib)
	if err != nil {
		h.internal(w, "read marks", err)
		return
	}
	h.writeJSON(w, 200, struct {
		RetCode int
		Marks   []storage.FileMark
	}{0, marks})
}

// LinkTarget returns the Head version that validated the path. Issuing the
// grant must still match this version, even for a link to an older snapshot.
func (c *Catalog) LinkTarget(ctx context.Context, l storage.PublicLink) (kind string, headVersion int64, err error) {
	if !object.ValidPath(l.Path) {
		return "", 0, ErrInvalidPath
	}
	ctx, release, err := c.admit(ctx, l.Owner)
	if err != nil {
		return "", 0, err
	}
	defer release()
	tree, err := c.DAVTree(ctx, l.Owner, l.Library)
	if err != nil {
		return "", 0, err
	}
	entry, err := tree.Entry(ctx, l.Path)
	if err != nil {
		return "", 0, err
	}
	if l.Kind == "Collect" && entry.Type == "Directory" {
		return "Collect", tree.Library.HeadVersion, nil
	}
	if l.Kind == "Collect" || entry.Type == "" || l.Path == "." || !object.ValidID(l.Snapshot) {
		return "", 0, ErrInvalidPath
	}
	pinned, err := c.publishedEntry(ctx, l.Owner, l.Library, l.Snapshot, l.Path)
	if err != nil {
		return "", 0, err
	}
	if pinned.Type != entry.Type {
		return "", 0, storage.ErrLibraryNotFound
	}
	return pinned.Type, tree.Library.HeadVersion, nil
}

func (c *Catalog) DownloadLink(w http.ResponseWriter, r *http.Request, l storage.PublicLink) error {
	ctx, release, err := c.admit(r.Context(), l.Owner)
	if err != nil {
		return err
	}
	defer release()
	name := path.Base(l.Path)
	attachment := func(filename string) {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	}
	if l.Kind == "Directory" {
		entries, _, err := c.archiveEntries(ctx, l.Owner, l.Library, fileSelection{CommitID: l.Snapshot, Directory: path.Dir(l.Path), Names: []string{name}})
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/zip")
		attachment(name + ".zip")
		if err := c.writeArchive(r.Context(), l.Owner, l.Library, entries, w); err != nil {
			panic(http.ErrAbortHandler)
		}
		return nil
	}
	entry, err := c.publishedEntry(ctx, l.Owner, l.Library, l.Snapshot, l.Path)
	if err != nil {
		return err
	}
	f, err := c.openEntryFile(ctx, l.Owner, l.Library, entry)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	attachment(name)
	http.ServeContent(w, r, name, time.Time{}, f.Content(r.Context()))
	return nil
}

func (c *Catalog) CollectFile(ctx context.Context, l storage.PublicLink, name string, body io.Reader) error {
	if !validUploadName(l.Path, name) {
		return ErrInvalidPath
	}
	ctx, release, err := c.admitWebChange(ctx, l.Owner, l.Library)
	if err != nil {
		return err
	}
	defer release()
	d, err := c.uploadDirectory(ctx, l.Owner, l.Library, l.Path)
	if err != nil {
		return err
	}
	id, err := d.tree.Upload(ctx, body, -1)
	if err != nil {
		return err
	}
	if d.target(name).Type != "" {
		name = d.copyName(name, false)
		if name == "" {
			return ErrInvalidPath
		}
	}
	e := object.DirectoryEntry{Type: "File", ID: id, ModifiedAt: c.core.now().UTC().Format(time.RFC3339)}
	root, err := d.tree.patch(ctx, d.tree.root, path.Join(l.Path, name), e)
	if err != nil {
		return err
	}
	_, err = c.publishWebRoot(ctx, l.Owner, d.tree.Library, root, "收件链接上传", storage.HeadChange{Collection: l.ID})
	return err
}
