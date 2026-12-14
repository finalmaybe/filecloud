package library

import (
	"math/big"
	"net/http"
	"net/url"
	"strconv"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/object"
)

type directoryListing struct {
	CommitID          *string `json:"CommitId"`
	Path, Parent      string
	Entries           []SnapshotEntry
	NextOffset, Total int
}

func (c *Catalog) listFiles(w http.ResponseWriter, r *http.Request) {
	h := c.core
	lib := r.PathValue("LibraryId")
	q, err := parseDirectoryQuery(r.URL.RawQuery)
	if err != nil || !validUUID(lib) {
		h.invalid(w)
		return
	}
	owner, _ := auth.UserID(r.Context())
	w.Header().Add("Vary", "Filecloud-Directory-Sizes")
	page, err := c.snapshot(r.Context(), owner, lib, q, r.Header.Get("Filecloud-Directory-Sizes") != "deferred")
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	if page.Kind != "Directory" {
		h.writeError(w, http.StatusNotFound, 2000, "directory not found")
		return
	}
	listing := directoryListing{Path: page.Path, Parent: page.Parent, Entries: page.Entries, NextOffset: page.Next, Total: page.Total}
	if page.CommitID != "" {
		listing.CommitID = &page.CommitID
	}
	h.writeJSON(w, http.StatusOK, struct {
		RetCode   int
		Message   string
		Directory directoryListing
	}{0, "success", listing})
}

func (c *Catalog) getLibrarySize(w http.ResponseWriter, r *http.Request) {
	h := c.core
	lib := r.PathValue("LibraryId")
	q, err := url.ParseQuery(r.URL.RawQuery)
	commit := q.Get("CommitId")
	dir := "."
	if values, ok := q["Path"]; ok {
		if len(values) != 1 || !object.ValidPath(values[0]) {
			h.invalid(w)
			return
		}
		dir = values[0]
		delete(q, "Path")
	}
	if err != nil || !validUUID(lib) || len(q) != 1 || len(q["CommitId"]) != 1 || !object.ValidID(commit) {
		h.invalid(w)
		return
	}
	owner, _ := auth.UserID(r.Context())
	ctx, release, err := c.admit(r.Context(), owner)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	defer release()
	done := h.store.UseLibrary(owner, lib)
	defer done()
	root, err := c.publishedEntry(ctx, owner, lib, commit, dir)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	if root.Type != "Directory" {
		h.writeError(w, http.StatusNotFound, 2000, "directory not found")
		return
	}
	size, err := c.measureEntry(ctx, owner, lib, root, make(map[string]entryTotals))
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	h.writeJSON(w, http.StatusOK, struct {
		RetCode     int
		Message     string
		Size, Items string
	}{0, "success", size.bytes.String(), new(big.Int).Sub(size.items, big.NewInt(1)).String()})
}

type directoryQuery struct {
	commit, path, sort string
	offset             int
	foldersOnly        bool
}

func parseDirectoryQuery(raw string) (directoryQuery, error) {
	q := directoryQuery{path: "."}
	params, err := url.ParseQuery(raw)
	if err != nil {
		return q, err
	}
	for key, values := range params {
		if len(values) != 1 || values[0] == "" {
			return q, ErrInvalidPage
		}
		value := values[0]
		switch key {
		case "CommitId":
			if !object.ValidID(value) {
				return q, ErrInvalidPage
			}
			q.commit = value
		case "Path":
			q.path = value
		case "Offset":
			q.offset, err = strconv.Atoi(value)
			if err != nil || strconv.Itoa(q.offset) != value {
				return q, ErrInvalidPage
			}
		case "FoldersOnly":
			if value != "1" {
				return q, ErrInvalidPage
			}
			q.foldersOnly = true
		case "Sort":
			switch value {
			case "name", "-name", "size", "-size", "modified", "-modified":
				q.sort = value
			default:
				return q, ErrInvalidPage
			}
		default:
			return q, ErrInvalidPage
		}
	}
	return q, nil
}
