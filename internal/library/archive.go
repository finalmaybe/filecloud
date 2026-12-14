package library

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

// A normal form submission lets the browser stream directly to its download
// manager instead of holding an entire ZIP in a JavaScript Blob.
func (c *Catalog) downloadArchive(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/x-www-form-urlencoded" {
		h.invalid(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := r.ParseForm(); err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			h.writeFileActionError(w, object.ErrPayloadTooLarge)
		} else {
			h.invalid(w)
		}
		return
	}
	for key, values := range r.PostForm {
		switch key {
		case "Names", "Except":
		case "Directory", "CommitId", "All":
			if len(values) != 1 {
				h.invalid(w)
				return
			}
		default:
			h.invalid(w)
			return
		}
	}
	all := r.PostForm.Get("All")
	q := fileSelection{Directory: r.PostForm.Get("Directory"), CommitID: r.PostForm.Get("CommitId"), All: all == "1", Names: r.PostForm["Names"], Except: r.PostForm["Except"]}
	if !object.ValidID(q.CommitID) || !object.ValidPath(q.Directory) || (all != "" && all != "1") {
		h.invalid(w)
		return
	}
	ctx, release, err := c.admit(r.Context(), owner)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	defer release()
	done := h.store.UseLibrary(owner, lib)
	defer done()
	entries, name, err := c.archiveEntries(ctx, owner, lib, q)
	if err != nil {
		h.writeFileActionError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Once streaming has started a partial archive must not look complete.
	if err := c.writeArchive(r.Context(), owner, lib, entries, w); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// Bound the central directory before sending any bytes. Names are relative to
// the displayed directory and come only from verified Directory objects.
func (c *Catalog) archiveEntries(ctx context.Context, owner, lib string, q fileSelection) ([]object.DirectoryEntry, string, error) {
	entry, err := c.publishedEntry(ctx, owner, lib, q.CommitID, q.Directory)
	if err != nil {
		return nil, "", err
	}
	if entry.Type != "Directory" {
		return nil, "", storage.ErrLibraryNotFound
	}
	dir, err := c.directory(ctx, owner, lib, entry.ID)
	if err != nil {
		return nil, "", err
	}
	items, _, err := q.split(dir)
	if err != nil {
		return nil, "", err
	}
	name := "Filecloud"
	if len(items) == 1 {
		name = items[0].Name
	}
	remaining := 32 << 20
	for i := 0; i < len(items); i++ {
		e := items[i]
		remaining -= len(e.Name)
		if remaining < 0 {
			return nil, "", object.ErrPayloadTooLarge
		}
		if e.Type != "Directory" {
			continue
		}
		d, err := c.directory(ctx, owner, lib, e.ID)
		if err != nil {
			return nil, "", err
		}
		if len(items)+len(d.Entries) > object.MaxDirectoryEntries {
			return nil, "", object.ErrPayloadTooLarge
		}
		for _, child := range d.Entries {
			child.Name = e.Name + "/" + child.Name
			items = append(items, child)
		}
	}
	return items, name, nil
}

func (c *Catalog) writeArchive(ctx context.Context, owner, lib string, entries []object.DirectoryEntry, out io.Writer) error {
	zw := zip.NewWriter(out)
	buf := make([]byte, 64<<10)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		stamp, _ := time.Parse(time.RFC3339, entry.ModifiedAt)
		header := zip.FileHeader{Name: entry.Name, Modified: stamp, Method: zip.Store}
		if entry.Type == "Directory" {
			header.Name += "/"
		}
		writer, err := zw.CreateHeader(&header)
		if err != nil {
			return err
		}
		if entry.Type == "Directory" {
			continue
		}
		file, err := c.openEntryFile(ctx, owner, lib, entry)
		if err != nil {
			return err
		}
		written, err := io.CopyBuffer(writer, file.Content(ctx), buf)
		if err != nil {
			return err
		}
		if written != file.Size {
			return io.ErrUnexpectedEOF
		}
	}
	return zw.Close()
}
