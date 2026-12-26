package library

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
	"golang.org/x/text/unicode/norm"
)

type indexResult struct {
	LibraryID                    string `json:"LibraryId"`
	LibraryName                  string
	CommitID                     string `json:"CommitId"`
	Path, ModifiedAt, Type, Size string
}

type indexPage struct {
	RetCode       int
	Indexing      bool
	Items         []indexResult
	NextPageToken string
	Categories    map[string]string `json:",omitempty"`
}

// Keep the Photos envelope for existing album clients.
type photoPage struct {
	RetCode       int
	Indexing      bool
	Photos        []indexResult
	NextPageToken string
}

type indexFilter struct {
	Owner, Library, Mode, Term, Kind, Since string
}

type indexToken struct {
	Filter     indexFilter
	Generation int64
	Expires    time.Time
	After      storage.IndexCursor
}

func (c *Catalog) discover(w http.ResponseWriter, r *http.Request) {
	h := c.core
	filter, limit, encoded, err := parseIndexQuery(r)
	if err != nil {
		h.invalid(w)
		return
	}
	ctx, release, err := c.admit(r.Context(), filter.Owner)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	defer release()
	w.Header().Set("Cache-Control", "private, no-store")
	if filter.Library != "" {
		if _, err := h.store.GetLibrary(ctx, filter.Owner, filter.Library); err != nil {
			h.writeBrowseError(w, err)
			return
		}
	}
	now := h.now().UTC()
	var token indexToken
	if encoded != "" {
		token, err = h.decodeIndexToken(encoded)
		if err != nil || token.Filter != filter {
			h.invalid(w)
			return
		}
		if !now.Before(token.Expires) {
			h.writeError(w, http.StatusGone, 2001, "index page expired")
			return
		}
	} else {
		generation, ready, err := h.store.IndexGeneration(ctx, filter.Owner, filter.Library)
		if err != nil {
			h.writeBrowseError(w, err)
			return
		}
		if !ready {
			w.Header().Set("Retry-After", "1")
			h.writeIndexPage(w, filter.Mode, indexPage{Indexing: true})
			return
		}
		token = indexToken{Filter: filter, Generation: generation, Expires: now.Add(_pageTokenLifetime)}
	}
	entries, err := h.store.IndexEntries(ctx, storage.IndexQuery{
		Owner: filter.Owner, Library: filter.Library, Mode: filter.Mode, Term: filter.Term, Kind: filter.Kind, Since: filter.Since,
		Generation: token.Generation, After: token.After, Limit: limit + 1, Now: now,
	})
	if err != nil {
		h.internal(w, "query file index", err)
		return
	}
	var page indexPage
	if len(entries) > limit {
		entries = entries[:limit]
		last := entries[limit-1]
		token.After = storage.IndexCursor{Modified: last.ModifiedAt, Library: last.LibraryID, Path: last.Path, Size: last.Size}
		page.NextPageToken, err = h.encodeIndexToken(token)
		if err != nil {
			h.internal(w, "encode index page", err)
			return
		}
	}
	page.Items = make([]indexResult, len(entries))
	for i, entry := range entries {
		item := indexResult{LibraryID: entry.LibraryID, LibraryName: entry.LibraryName, CommitID: entry.CommitID,
			Path: entry.Path, ModifiedAt: entry.ModifiedAt, Type: "File", Size: strconv.FormatInt(entry.Size, 10)}
		if entry.Kind == "directory" {
			item.Type, item.Size = "Directory", ""
		}
		page.Items[i] = item
	}
	if filter.Mode == "largest" && encoded == "" && filter.Library == "" && filter.Kind == "file" {
		counts, err := h.store.IndexCategories(ctx, filter.Owner, token.Generation, now)
		if err != nil {
			h.internal(w, "summarize file index", err)
			return
		}
		page.Categories = make(map[string]string, len(counts))
		for key, bytes := range counts {
			page.Categories[key] = strconv.FormatInt(bytes, 10)
		}
	}
	h.writeIndexPage(w, filter.Mode, page)
}

func (h *handler) writeIndexPage(w http.ResponseWriter, mode string, page indexPage) {
	status := http.StatusOK
	if page.Indexing {
		status = http.StatusAccepted
	}
	if mode == "photos" {
		h.writeJSON(w, status, photoPage{Indexing: page.Indexing, Photos: page.Items, NextPageToken: page.NextPageToken})
		return
	}
	h.writeJSON(w, status, page)
}

func parseIndexQuery(r *http.Request) (indexFilter, int, string, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return indexFilter{}, 0, "", err
	}
	for _, values := range q {
		if len(values) != 1 {
			return indexFilter{}, 0, "", ErrInvalidPage
		}
	}
	owner, _ := auth.UserID(r.Context())
	f := indexFilter{Owner: owner, Library: q.Get("LibraryId"), Term: q.Get("Query"), Mode: "photos"}
	if (f.Library != "" && !validUUID(f.Library)) || !utf8.ValidString(f.Term) || len(f.Term) > 1024 || strings.ContainsRune(f.Term, 0) {
		return f, 0, "", ErrInvalidPage
	}
	f.Term = strings.ToLower(norm.NFC.String(strings.TrimSpace(f.Term)))
	q.Del("LibraryId")
	q.Del("Query")
	if r.URL.Path == "/v1/discover" {
		f.Mode, f.Kind, f.Since = q.Get("Mode"), q.Get("Kind"), q.Get("Since")
		if err := f.normalize(); err != nil {
			return f, 0, "", err
		}
		q.Del("Mode")
		q.Del("Kind")
		q.Del("Since")
	}
	limit, encoded, err := parsePagination(q)
	return f, limit, encoded, err
}

func (f *indexFilter) normalize() error {
	switch f.Kind {
	case "", "all", "file", "directory", "image", "pdf", "document", "spreadsheet", "presentation", "text", "video", "audio", "archive", "code", "other":
	default:
		return ErrInvalidPage
	}
	switch f.Mode {
	case "largest":
		if f.Term != "" || f.Since != "" || f.Kind == "directory" {
			return ErrInvalidPage
		}
		if f.Kind == "" || f.Kind == "all" {
			f.Kind = "file"
		}
	case "search":
		if f.Term == "" {
			return ErrInvalidPage
		}
		if f.Kind == "" {
			f.Kind = "all"
		}
		if f.Since != "" {
			t, err := time.Parse(time.RFC3339, f.Since)
			if err != nil || t.Nanosecond() != 0 {
				return ErrInvalidPage
			}
			f.Since = t.UTC().Format(time.RFC3339)
		}
	default:
		return ErrInvalidPage
	}
	return nil
}

const indexTokenPurpose = "file-index-page-v1"

func (h *handler) encodeIndexToken(token indexToken) (string, error) {
	data, err := json.Marshal(token)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, h.pageTokenAEAD.NonceSize())
	rand.Read(nonce)
	sealed := h.pageTokenAEAD.Seal(nonce, nonce, data, []byte(indexTokenPurpose))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (h *handler) decodeIndexToken(encoded string) (indexToken, error) {
	var token indexToken
	if len(encoded) > 16384 {
		return token, ErrInvalidPage
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	n := h.pageTokenAEAD.NonceSize()
	if err != nil || len(sealed) < n+h.pageTokenAEAD.Overhead() {
		return token, ErrInvalidPage
	}
	data, err := h.pageTokenAEAD.Open(nil, sealed[:n], sealed[n:], []byte(indexTokenPurpose))
	if err != nil {
		return token, ErrInvalidPage
	}
	if err := json.Unmarshal(data, &token); err != nil {
		return token, ErrInvalidPage
	}
	return token, nil
}
