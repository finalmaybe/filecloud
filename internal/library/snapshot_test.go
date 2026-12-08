package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestDirectorySortBeforePaging(t *testing.T) {
	h, s, _ := newTestHandler(t)
	defer closeStore(t, s)
	createHeadLibrary(t, h)
	block := object.ID([]byte("ab"))
	if _, err := s.PutObject(t.Context(), _ownerID, _headLibraryID, "blocks", block, strings.NewReader("ab")); err != nil {
		t.Fatal(err)
	}
	file := putMetadata(t, s, "files", fmt.Sprintf(`{"Blocks":[%q],"Size":"2","Type":"File","Version":1}`, block))
	empty := putMetadata(t, s, "files", `{"Blocks":[],"Size":"0","Type":"File","Version":1}`)
	entry := func(name, kind, id string, day int) string {
		return fmt.Sprintf(`{"Id":%q,"ModifiedAt":"2026-08-%02dT00:00:00Z","Name":%q,"Type":%q}`, id, day, name, kind)
	}
	dir := func(entries []string) string {
		return putMetadata(t, s, "directories", `{"Entries":[`+strings.Join(entries, ",")+`],"Type":"Directory","Version":1}`)
	}
	var files []string
	for i := range 50 {
		files = append(files, entry(fmt.Sprintf("m%02d", i), "File", file, 1))
	}
	root := []string{entry("a", "Directory", dir(files[:6]), 2)} // 12 bytes, larger than every file.
	root = append(root, files...)
	root = append(root, entry("z", "File", empty, 3))
	commit := putCommit(t, s, _ownerID, nil, dir(root))
	publishHead(t, h, commit, `"head-version-0"`, 200, 0)
	for _, tc := range []struct{ order, first, lastOnFirst, next, last string }{
		{"size", "z", "m48", "m49", "a"},
		{"-size", "a", "m01", "m00", "z"},
		{"modified", "m00", "m49", "a", "z"},
		{"-modified", "z", "m02", "m01", "m00"},
		{"name", "a", "m48", "m49", "z"},
		{"-name", "z", "m01", "m00", "a"},
	} {
		t.Run(tc.order, func(t *testing.T) {
			read := func(offset int) directoryListing {
				t.Helper()
				url := fmt.Sprintf("/v1/libraries/%s/files?CommitId=%s&Sort=%s&Offset=%d", _headLibraryID, commit, tc.order, offset)
				r := httptest.NewRequest("GET", url, nil)
				r.Header.Set("Authorization", "Bearer "+_ownerToken)
				r.Header.Set("Filecloud-Directory-Sizes", "deferred")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				assertStatusCode(t, w, 200, 0)
				var v struct{ Directory directoryListing }
				if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
					t.Fatal(err)
				}
				return v.Directory
			}
			first := read(0)
			if len(first.Entries) != 50 || first.Entries[0].Name != tc.first || first.Entries[49].Name != tc.lastOnFirst || first.NextOffset != 50 {
				t.Fatalf("unexpected first page: %+v", first)
			}
			next := read(first.NextOffset)
			if len(next.Entries) != 2 || next.Entries[0].Name != tc.next || next.Entries[1].Name != tc.last || next.NextOffset != 0 {
				t.Fatalf("unexpected last page: %+v", next)
			}
		})
	}
}

func TestSnapshotPinnedPathsAndPaging(t *testing.T) {
	h, s, _ := newTestHandler(t)
	defer closeStore(t, s)
	c := h.(*Catalog)
	createHeadLibrary(t, h)
	const endpoint = "/v1/libraries/" + _headLibraryID + "/files"
	readDirectory := func(query string) directoryListing {
		t.Helper()
		res := serve(h, "GET", endpoint+query, "", _ownerToken)
		assertStatusCode(t, res, 200, 0)
		var result struct{ Directory directoryListing }
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Directory
	}
	if d := readDirectory(""); d.CommitID != nil || d.Entries == nil || len(d.Entries) != 0 || d.Path != "." {
		t.Fatal("expected unpublished root")
	}
	assertStatusCode(t, serve(h, "GET", endpoint, "", _otherToken), 404, 2000)
	assertStatusCode(t, serve(h, "GET", endpoint+"?Offset=bad", "", ""), 401, 1001)
	empty := putMetadata(t, s, "directories", `{"Entries":[],"Type":"Directory","Version":1}`)
	block := object.ID([]byte("a"))
	if _, err := s.PutObject(t.Context(), _ownerID, _headLibraryID, "blocks", block, strings.NewReader("a")); err != nil {
		t.Fatal(err)
	}
	file := putMetadata(t, s, "files", fmt.Sprintf(`{"Blocks":[%q],"Size":"1","Type":"File","Version":1}`, block))
	var entries []string
	for i := range 55 {
		entries = append(entries, fmt.Sprintf(`{"Id":%q,"ModifiedAt":"2026-08-09T00:00:00Z","Name":"观测%02d","Type":"File"}`, file, i))
	}
	root := putMetadata(t, s, "directories", `{"Entries":[`+strings.Join(entries, ",")+`],"Type":"Directory","Version":1}`)
	id := putCommit(t, s, _ownerID, nil, root)
	if _, e := c.Snapshot(t.Context(), _ownerID, _headLibraryID, id, ".", 0); !errors.Is(e, storage.ErrLibraryNotFound) {
		t.Fatal("unpublished snapshot visible")
	}
	assertStatusCode(t, serve(h, "GET", endpoint+"?CommitId="+id, "", _ownerToken), 404, 2000)
	publishHead(t, h, id, `"head-version-0"`, 200, 0)
	first := readDirectory("")
	if first.CommitID == nil || *first.CommitID != id || first.NextOffset != 50 || len(first.Entries) != 50 {
		t.Fatal("wrong directory first page")
	}
	next := putCommit(t, s, _ownerID, []string{id}, empty)
	publishHead(t, h, next, `"head-version-1"`, 200, 0)
	const sizeURL = "/v1/libraries/" + _headLibraryID + "/size?CommitId="
	for commit, want := range map[string]string{id: "55", next: "0"} {
		res := serve(h, "GET", sizeURL+commit, "", _ownerToken)
		assertStatusCode(t, res, 200, 0)
		var result struct{ Size string }
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || result.Size != want {
			t.Fatalf("logical size: got %q, want %q (%v)", result.Size, want, err)
		}
	}
	assertStatusCode(t, serve(h, "GET", sizeURL+id, "", _otherToken), 404, 2000)
	second := readDirectory(fmt.Sprintf("?CommitId=%s&Offset=%d", *first.CommitID, first.NextOffset))
	if len(second.Entries) != 5 || second.Entries[0].Name != "观测50" || second.NextOffset != 0 {
		t.Fatal("directory pagination followed the new Head")
	}
	if d := readDirectory(""); d.CommitID == nil || *d.CommitID != next || d.Entries == nil || len(d.Entries) != 0 {
		t.Fatal("expected published empty directory")
	}
	for _, query := range []string{"?Offset=-1", "?Offset=z", "?Offset=30", "?Offset=1&Offset=2", "?Path=..", "?CommitId=bad", "?other=1", "?Sort=", "?Sort=type", "?Sort=name&Sort=size"} {
		assertStatusCode(t, serve(h, "GET", endpoint+query, "", _ownerToken), 400, 1000)
	}
	assertStatusCode(t, serve(h, "GET", endpoint+"?CommitId="+id, "", _otherToken), 404, 2000)
	assertStatusCode(t, serve(h, "GET", endpoint+"?Path=missing", "", _ownerToken), 404, 2000)
	assertStatusCode(t, serve(h, "GET", endpoint+"?CommitId="+id+"&Path=%E8%A7%82%E6%B5%8B54", "", _ownerToken), 404, 2000)
	v, e := c.Snapshot(t.Context(), _ownerID, _headLibraryID, id, "观测54", 0)
	if e != nil || v.ID != file || v.Kind != "File" || v.Blocks != 1 {
		t.Fatal("file metadata", e)
	}
	if _, e = c.Snapshot(t.Context(), _ownerID, _headLibraryID, next, "观测54", 0); !errors.Is(e, storage.ErrLibraryNotFound) {
		t.Fatal("missing path")
	}
	if _, e = c.Snapshot(t.Context(), "other", _headLibraryID, id, ".", 0); !errors.Is(e, storage.ErrLibraryNotFound) {
		t.Fatal("other owner read snapshot")
	}
	f, _, err := s.GetObject(t.Context(), _ownerID, _headLibraryID, "files", file)
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	f.Close()
	if err = os.Chmod(name, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(name, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Snapshot(t.Context(), _ownerID, _headLibraryID, id, "观测54", 0); !errors.Is(err, object.ErrInvalidPersistedObject) {
		t.Fatal("corrupt file accepted", err)
	}
}
