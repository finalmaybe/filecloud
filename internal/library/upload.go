package library

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
	"golang.org/x/text/cases"
)

// A browser may publish only blocks it supplied, not arbitrary object IDs.
// Scope receipts to this library and the exact length of the block. No upload
// session or temporary copy of the whole file needs to survive between requests.
func uploadScope(owner, lib string, size int64) []byte {
	return []byte("upload-block/" + owner + "/" + lib + "/" + strconv.FormatInt(size, 10))
}

func (h *handler) uploadBlock(w http.ResponseWriter, r *http.Request) {
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	done := h.store.UseTransfer(owner, lib)
	defer done()
	id := r.Header.Get("Filecloud-Block-Id")
	if _, ok := h.receiveBlock(w, r, owner, lib, id); !ok {
		return
	}
	digest, _ := hex.DecodeString(id)
	aead := h.pageTokenAEAD
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	sealed := aead.Seal(nonce, nonce, digest, uploadScope(owner, lib, r.ContentLength))
	h.writeJSON(w, http.StatusOK, struct {
		RetCode int
		Message string
		Receipt string
	}{0, "success", base64.RawURLEncoding.EncodeToString(sealed)})
}

type uploadTarget struct {
	Name, Type, Version, ModifiedAt string
}

type uploadDirectory struct {
	tree   DAVTree
	path   string
	byName map[string]object.DirectoryEntry
	fold   cases.Caser
}

func (c *Catalog) uploadDirectory(ctx context.Context, owner, lib, dir string) (uploadDirectory, error) {
	tree, err := c.DAVTree(ctx, owner, lib)
	if err != nil {
		return uploadDirectory{}, err
	}
	parent, err := tree.Entry(ctx, dir)
	if err != nil {
		return uploadDirectory{}, err
	}
	if parent.Type != "Directory" {
		return uploadDirectory{}, storage.ErrLibraryNotFound
	}
	listing, err := tree.Directory(ctx, parent.ID)
	if err != nil {
		return uploadDirectory{}, err
	}
	d := uploadDirectory{tree: tree, path: dir, byName: make(map[string]object.DirectoryEntry, len(listing.Entries)), fold: cases.Fold()}
	for _, e := range listing.Entries {
		d.byName[d.fold.String(e.Name)] = e
	}
	return d, nil
}

func validUploadName(dir, name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/") && object.ValidPath(path.Join(dir, name))
}

func (d uploadDirectory) target(name string) uploadTarget {
	e := d.byName[d.fold.String(name)]
	v := uploadTarget{Name: e.Name, Type: e.Type, ModifiedAt: e.ModifiedAt}
	if e.Type == "File" && e.Name == name {
		// A sibling upload changes Head but does not change this authorization.
		v.Version = object.ID([]byte(path.Join(d.path, name) + "\x00" + e.ID + e.ModifiedAt))
	}
	return v
}

func (c *Catalog) checkUploadNames(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	var q struct {
		Directory string
		Names     []string
	}
	if !h.uploadJSON(w, r, 1<<20, &q) {
		return
	}
	if !object.ValidPath(q.Directory) || len(q.Names) == 0 || len(q.Names) > 1000 {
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
	d, err := c.uploadDirectory(ctx, owner, lib, q.Directory)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	targets := make([]uploadTarget, len(q.Names))
	for i, name := range q.Names {
		if !validUploadName(q.Directory, name) {
			targets[i].Type = "Invalid"
			continue
		}
		targets[i] = d.target(name)
	}
	h.writeJSON(w, http.StatusOK, struct {
		RetCode int
		Message string
		Targets []uploadTarget
	}{0, "success", targets})
}

func (h *handler) uploadJSON(w http.ResponseWriter, r *http.Request, limit int64, out any) bool {
	data, ok := h.readJSONBody(w, r, limit)
	if !ok {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if !utf8.Valid(data) || !validJSONSurrogates(data) {
		h.invalid(w)
		return false
	}
	if err := dec.Decode(out); errors.Is(err, object.ErrPayloadTooLarge) {
		h.writeError(w, http.StatusRequestEntityTooLarge, 3005, "too many blocks")
		return false
	} else if err != nil || len(bytes.TrimSpace(data[dec.InputOffset():])) != 0 {
		h.invalid(w)
		return false
	}
	return true
}

type uploadRequest struct {
	Directory, Name, Mode, Version string
	Size                           *int64
	Blocks                         uploadReceipts
}

type uploadReceipts []string

func (blocks *uploadReceipts) UnmarshalJSON(data []byte) error {
	// Base64 receipts have no commas. Bound the slice before allocating it:
	// a manifest of tiny invalid strings can fit millions of items in 24 MiB.
	if bytes.Count(data, []byte{','}) >= object.MaxFileBlocks {
		return object.ErrPayloadTooLarge
	}
	return json.Unmarshal(data, (*[]string)(blocks))
}

func (q uploadRequest) validTarget() bool {
	if !object.ValidPath(q.Directory) || !validUploadName(q.Directory, q.Name) {
		return false
	}
	switch q.Mode {
	case "create", "keep":
		return q.Version == ""
	case "replace":
		return object.ValidID(q.Version)
	}
	return false
}

func (h *handler) uploadFile(owner, lib string, q uploadRequest) (object.File, bool) {
	if q.Size == nil || *q.Size < 0 || q.Blocks == nil || int64(len(q.Blocks)) != (*q.Size+object.MaxBlockSize-1)/object.MaxBlockSize {
		return object.File{}, false
	}
	file := object.File{Size: *q.Size, Blocks: make([]string, len(q.Blocks))}
	aead := h.pageTokenAEAD
	n := aead.NonceSize()
	for i, receipt := range q.Blocks {
		sealed, err := base64.RawURLEncoding.DecodeString(receipt)
		if err != nil || len(sealed) != n+sha256.Size+aead.Overhead() {
			return object.File{}, false
		}
		size := min(object.MaxBlockSize, file.Size-int64(i)*object.MaxBlockSize)
		digest, err := aead.Open(nil, sealed[:n], sealed[n:], uploadScope(owner, lib, size))
		if err != nil {
			return object.File{}, false
		}
		file.Blocks[i] = hex.EncodeToString(digest)
	}
	return file, true
}

func (c *Catalog) publishUpload(w http.ResponseWriter, r *http.Request) {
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
	var q uploadRequest
	// Up to 262144 receipts (80 base64 characters each) for a 1 TiB file.
	if !h.uploadJSON(w, r, 24<<20, &q) {
		return
	}
	if q.Size != nil && *q.Size > object.MaxFileSize {
		h.writeError(w, http.StatusRequestEntityTooLarge, 3005, "file too large")
		return
	}
	if !q.validTarget() {
		h.invalid(w)
		return
	}
	file, ok := h.uploadFile(owner, lib, q)
	if !ok {
		h.invalid(w)
		return
	}
	done := h.store.UseLibrary(owner, lib)
	defer done()
	name, commit, err := c.commitUpload(r.Context(), owner, lib, q, file)
	switch {
	case errors.Is(err, storage.ErrHeadConflict):
		h.writeError(w, http.StatusPreconditionFailed, 3002, "upload target changed")
	case errors.Is(err, storage.ErrDAVLocked):
		h.writeDAVLocked(w)
	case errors.Is(err, object.ErrPayloadTooLarge):
		h.writeError(w, http.StatusRequestEntityTooLarge, 3005, "upload too large")
	case errors.Is(err, storage.ErrUploadRateLimited), errors.Is(err, storage.ErrUploadUnavailable):
		h.handleUploadError(w, err)
	case err != nil:
		h.writeBrowseError(w, err)
	default:
		h.writeJSON(w, http.StatusOK, struct {
			RetCode       int
			Message, Name string
			CommitID      string `json:"CommitId"`
		}{0, "success", name, commit})
	}
}

func (c *Catalog) commitUpload(ctx context.Context, owner, lib string, q uploadRequest, file object.File) (string, string, error) {
	release, ok := c.core.headLimiter.tryAcquire(owner, lib)
	if !ok {
		return "", "", ErrHistoryBusy
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, c.core.headValidation.RequestTimeout)
	defer cancel()
	d, err := c.uploadDirectory(ctx, owner, lib, q.Directory)
	if err != nil {
		return "", "", err
	}
	name := q.Name
	target := d.target(name)
	switch q.Mode {
	case "create":
		if target.Type != "" {
			return "", "", storage.ErrHeadConflict
		}
	case "replace":
		if target.Version != q.Version {
			return "", "", storage.ErrHeadConflict
		}
	case "keep":
		name = d.copyName(name)
		if name == "" {
			return "", "", ErrInvalidPath
		}
	}
	filePath := path.Join(q.Directory, name)
	id, err := d.tree.put(ctx, "files", file.Bytes())
	if err != nil {
		return "", "", err
	}
	if q.Mode == "replace" && d.byName[d.fold.String(name)].ID == id {
		return name, *d.tree.Library.HeadCommitID, c.confirmUnchangedUpload(ctx, d.tree.Library, filePath)
	}
	entry := object.DirectoryEntry{Type: "File", ID: id, ModifiedAt: c.core.now().UTC().Format(time.RFC3339)}
	root, err := d.tree.patch(ctx, d.tree.root, filePath, entry)
	if err != nil {
		return "", "", err
	}
	commit, err := c.publishWebRoot(ctx, owner, d.tree.Library, root, "上传文件", storage.HeadChange{})
	return name, commit, err
}

// Even when identical bytes need no new commit, confirm the lock set and
// Head in a single transaction before reporting success.
func (c *Catalog) confirmUnchangedUpload(ctx context.Context, lib storage.Library, name string) error {
	h := c.core
	locks, err := h.store.DAVLocks(ctx, lib.OwnerUserID, lib.ID, h.now())
	if err != nil {
		return err
	}
	for _, lock := range locks {
		if lock.Covers(name) {
			return storage.ErrDAVLocked
		}
	}
	return h.store.ApplyDAV(ctx, lib, storage.DAVChange{Checked: locks}, h.now())
}

func (d uploadDirectory) copyName(name string) string {
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	base := strings.TrimSuffix(name, ext)
	for i := 1; i <= len(d.byName)+1; i++ {
		suffix := " (" + strconv.Itoa(i) + ")" + ext
		for base != "" && !validUploadName(d.path, base+suffix) {
			_, n := utf8.DecodeLastRuneInString(base)
			base = base[:len(base)-n]
		}
		if base == "" {
			return ""
		}
		candidate := base + suffix
		if _, exists := d.byName[d.fold.String(candidate)]; !exists {
			return candidate
		}
	}
	return ""
}
