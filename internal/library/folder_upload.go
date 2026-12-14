package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

const maxFolderItems = 10000

type folderUpload struct {
	Directory, Name, Mode string
	Items                 folderItems
}

type folderItems []folderItem

type folderItem struct {
	Path   string
	Folder bool
	Size   *int64
	Blocks uploadReceipts
}

// A 24 MiB body can contain millions of empty items. Limit the decoded list too.
func (items *folderItems) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return ErrInvalidPath
	}
	*items = make(folderItems, 0)
	for dec.More() {
		if len(*items) == maxFolderItems {
			return object.ErrPayloadTooLarge
		}
		*items = append(*items, folderItem{})
		if err := dec.Decode(&(*items)[len(*items)-1]); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}

func (c *Catalog) publishFolder(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	release, err := h.store.AcquireObjectUpload(owner)
	if err != nil {
		h.handleUploadError(w, err)
		return
	}
	defer release()
	var q folderUpload
	if !h.uploadJSON(w, r, 24<<20, &q) {
		return
	}
	if !object.ValidPath(q.Directory) || !validUploadName(q.Directory, q.Name) || (q.Mode != "create" && q.Mode != "keep") || q.Items == nil {
		h.invalid(w)
		return
	}
	ctx, done, err := c.admitWebChange(r.Context(), owner, lib)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	defer done()
	name, commit, err := c.commitFolder(ctx, owner, lib, q)
	h.writeUploadResult(w, name, commit, err)
}

func (c *Catalog) commitFolder(ctx context.Context, owner, lib string, q folderUpload) (string, string, error) {
	d, err := c.uploadDirectory(ctx, owner, lib, q.Directory)
	if err != nil {
		return "", "", err
	}
	name := q.Name
	if q.Mode == "keep" {
		name = d.copyName(name, true)
		if name == "" {
			return "", "", ErrInvalidPath
		}
	} else if d.target(name).Type != "" {
		return "", "", storage.ErrHeadConflict
	}
	root := path.Join(q.Directory, name)
	stamp := c.core.now().UTC().Format(time.RFC3339)
	dirs := map[string]*object.Directory{".": {}}
	order := []string{"."}
	names := make(map[string]bool, len(q.Items))
	files := 0
	for _, item := range q.Items {
		if item.Path == "." || !object.ValidPath(item.Path) || !object.ValidPath(root+"/"+item.Path) || names[item.Path] {
			return "", "", ErrInvalidPath
		}
		names[item.Path] = true
		parent := path.Dir(item.Path)
		if item.Folder {
			if item.Size != nil || item.Blocks != nil {
				return "", "", ErrInvalidPath
			}
			parent = item.Path
		} else {
			files++
		}
		// Add ancestors before their children, including implicit directories
		// from a browser that only provides relative file paths.
		start := len(order)
		for p := parent; dirs[p] == nil; p = path.Dir(p) {
			dirs[p] = &object.Directory{}
			order = append(order, p)
		}
		slices.Reverse(order[start:])
		if files+len(order)-1 > maxFolderItems {
			return "", "", object.ErrPayloadTooLarge
		}
		if item.Folder {
			continue
		}
		if item.Size != nil && *item.Size > object.MaxFileSize {
			return "", "", object.ErrPayloadTooLarge
		}
		file, ok := c.core.uploadFile(owner, lib, uploadRequest{Size: item.Size, Blocks: item.Blocks})
		if !ok {
			return "", "", ErrInvalidPath
		}
		id, err := d.tree.put(ctx, "files", file.Bytes())
		if err != nil {
			return "", "", err
		}
		dirs[parent].Entries = append(dirs[parent].Entries, object.DirectoryEntry{Name: path.Base(item.Path), ID: id, Type: "File", ModifiedAt: stamp})
	}
	var entry object.DirectoryEntry
	for _, p := range slices.Backward(order) {
		id, err := d.tree.putDirectory(ctx, *dirs[p])
		if err != nil {
			return "", "", err
		}
		entry = object.DirectoryEntry{Name: path.Base(p), ID: id, Type: "Directory", ModifiedAt: stamp}
		if p != "." {
			parent := dirs[path.Dir(p)]
			parent.Entries = append(parent.Entries, entry)
		}
	}
	updated, err := d.tree.patch(ctx, d.tree.root, root, entry)
	if errors.Is(err, ErrDAVConflict) {
		return "", "", storage.ErrHeadConflict
	}
	if err != nil {
		return "", "", err
	}
	commit, err := c.publishWebRoot(ctx, owner, d.tree.Library, updated, "上传文件夹", storage.HeadChange{})
	return name, commit, err
}
