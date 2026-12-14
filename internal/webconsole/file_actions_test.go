package webconsole_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/object"
)

func (f *fixture) fileChange(lib, endpoint string, body any, want int) (string, string) {
	f.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	w := f.libraryAPI("POST", "/"+lib+"/"+endpoint, string(data))
	var got struct{ CommitID, Name, Reason string }
	if w.Code != want || json.Unmarshal(w.Body.Bytes(), &got) != nil || want == 200 && !object.ValidID(got.CommitID) {
		f.t.Fatalf("%s status=%d, want %d; response %s", endpoint, w.Code, want, w.Body)
	}
	if want == 503 && got.Reason != "DAVLocked" {
		f.t.Fatal("missing DAV lock reason")
	}
	return got.CommitID, got.Name
}

func (f *fixture) archive(lib string, form url.Values) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest("POST", origin+"/v1/libraries/"+lib+"/archive", strings.NewReader(form.Encode()))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(f.cookie)
	w := httptest.NewRecorder()
	f.config.Catalog.ServeHTTP(w, r)
	return w
}

func TestWebFileActionsAtomic(t *testing.T) {
	d := newDrive(t)
	d.call(201, "MKCOL", "A/", "")
	d.call(201, "MKCOL", "A/sub/", "")
	d.call(201, "MKCOL", "B/", "")
	d.call(201, "PUT", "A/a.txt", "alpha")
	d.call(201, "PUT", "A/b.txt", "beta")
	d.call(201, "PUT", "A/n", "number me")
	d.call(201, "PUT", "A/n%20(1)", "keep name")
	d.call(201, "PUT", "B/n", "original")
	d.call(201, "PUT", "B/B.txt", "existing")
	head := func() string {
		lib, err := d.db.GetLibrary(t.Context(), d.owner, d.lib)
		if err != nil {
			t.Fatal(err)
		}
		return *lib.HeadCommitID
	}
	old := head()
	q := map[string]any{"Action": "move", "Directory": "A", "CommitId": old, "Names": []string{"a.txt", "b.txt", "n", "n (1)"}, "Destination": "B"}
	d.fileChange(d.lib, "file-actions", q, 409)
	if head() != old {
		t.Fatal("collision partially moved the batch")
	}
	q["KeepBoth"] = true
	lock := d.call(200, "LOCK", "A/b.txt", lockInfo, "Depth", "0").Header().Get("Lock-Token")
	d.fileChange(d.lib, "file-actions", q, 503)
	if head() != old {
		t.Fatal("lock failure changed Head")
	}
	d.call(204, "UNLOCK", "A/b.txt", "", "Lock-Token", lock)
	moved, _ := d.fileChange(d.lib, "file-actions", q, 200)
	d.fileChange(d.lib, "file-actions", q, 412)
	if d.call(200, "GET", "B/b%20(1).txt", "").Body.String() != "beta" || d.call(200, "GET", "B/B.txt", "").Body.String() != "existing" {
		t.Fatal("keep both overwrote a file")
	}
	if d.call(200, "GET", "B/n%20(1)", "").Body.String() != "keep name" || d.call(200, "GET", "B/n%20(2)", "").Body.String() != "number me" {
		t.Fatal("numbering displaced another selected name")
	}
	for _, action := range []string{"move", "copy"} {
		d.fileChange(d.lib, "file-actions", map[string]any{"Action": action, "Directory": ".", "CommitId": moved, "Names": []string{"A"}, "Destination": "A/sub"}, 400)
	}
	for _, name := range []string{".", "..", "sub/name", `a\b`, "CON", "invalid.", "e\u0301", ".filecloud-internal-unsafe"} {
		d.fileChange(d.lib, "file-actions", map[string]any{"Action": "mkdir", "Directory": ".", "CommitId": moved, "Name": name}, 400)
	}
	d.fileChange(d.lib, "file-actions", map[string]any{"Action": "rename", "Directory": ".", "CommitId": moved, "Names": []string{"A"}, "Name": "b"}, 409)
	renamed, _ := d.fileChange(d.lib, "file-actions", map[string]any{"Action": "rename", "Directory": ".", "CommitId": moved, "Names": []string{"A"}, "Name": "a"}, 200)
	copied, _ := d.fileChange(d.lib, "file-actions", map[string]any{"Action": "copy", "Directory": ".", "CommitId": renamed, "Names": []string{"B"}, "Destination": "a/sub"}, 200)
	if d.call(200, "GET", "a/sub/B/a.txt", "").Body.String() != "alpha" {
		t.Fatal("subtree copy lost content")
	}
	deletion := map[string]any{"Action": "delete", "Directory": ".", "CommitId": copied, "All": true}
	lock = d.call(200, "LOCK", "a/sub/B/a.txt", lockInfo, "Depth", "0").Header().Get("Lock-Token")
	d.fileChange(d.lib, "file-actions", deletion, 503)
	d.call(204, "UNLOCK", "a/sub/B/a.txt", "", "Lock-Token", lock)
	if trash, err := d.config.Catalog.ListTrash(t.Context(), d.owner, d.lib, 0); err != nil || len(trash) != 0 || head() != copied {
		t.Fatal("rejected deletion or rename left trash records")
	}
	d.fileChange(d.lib, "file-actions", deletion, 200)
	trash, err := d.config.Catalog.ListTrash(t.Context(), d.owner, d.lib, 0)
	if err != nil || len(trash) != 2 || trash[0].Source != copied || trash[1].Source != copied {
		t.Fatalf("batch trash = %d entries, %v", len(trash), err)
	}
	if err := d.config.Catalog.RestoreSelectedTrash(t.Context(), d.owner, d.lib, []int64{trash[0].ID, trash[1].ID}); err != nil {
		t.Fatal(err)
	}
	if d.call(200, "GET", "a/sub/B/a.txt", "").Body.String() != "alpha" {
		t.Fatal("batch restore lost content")
	}
}

func TestWebFolderUploadAndArchive(t *testing.T) {
	f := newFixture(t)
	f.login()
	lib, _ := auth.NewUserID(nil)
	other, _ := auth.NewUserID(nil)
	for _, id := range []string{lib, other} {
		if f.libraryAPI("PUT", "/"+id, `{"Name":"`+id+`"}`).Code != 201 {
			t.Fatal("create library")
		}
	}
	data := bytes.Repeat([]byte{5}, object.MaxBlockSize)
	parts := []string{f.uploadBlock(lib, data), f.uploadBlock(lib, []byte("tail"))}
	file := map[string]any{"Path": "子目录/表格 📊.bin", "Size": len(data) + 4, "Blocks": parts}
	q := map[string]any{"Directory": ".", "Mode": "create", "Name": "报告", "Items": []any{file}}
	f.fileChange(other, "uploads/folders", q, 400)
	f.fileChange(other, "uploads/folders", map[string]any{"Directory": ".", "Name": "empty", "Mode": "create", "Items": []any{}}, 200)
	for _, bad := range []string{"../escape", "/outside", "a//bad", "docs/AUX", "x/./dir"} {
		q["Items"] = []any{file, map[string]any{"Path": bad, "Folder": true}}
		f.fileChange(lib, "uploads/folders", q, 400)
	}
	q["Items"] = []any{file, map[string]any{"Path": "Same", "Folder": true}, map[string]any{"Path": "same", "Size": 0, "Blocks": []string{}}}
	f.fileChange(lib, "uploads/folders", q, 409)
	var deep []map[string]any
	for i := range 50 {
		deep = append(deep, map[string]any{"Path": fmt.Sprintf("%d/", i) + strings.Repeat("b/", 200) + "x", "Folder": true})
	}
	q["Items"] = deep
	f.fileChange(lib, "uploads/folders", q, 413)
	q["Items"] = []any{file, map[string]any{"Path": "missing", "Size": 8, "Blocks": []string{}}}
	f.fileChange(lib, "uploads/folders", q, 400)
	// Invalid manifests never initialized Head. A virgin library accepts an empty folder.
	first, _ := f.fileChange(lib, "file-actions", map[string]any{"Action": "mkdir", "Directory": ".", "Name": "empty"}, 200)
	q["Items"] = []any{file, map[string]any{"Path": "nested/empty", "Folder": true}, map[string]any{"Path": "zero", "Size": 0, "Blocks": []string{}}}
	id, _ := f.fileChange(lib, "uploads/folders", q, 200)
	f.fileChange(lib, "uploads/folders", q, 412)
	q["Mode"] = "keep"
	if _, name := f.fileChange(lib, "uploads/folders", q, 200); name != "报告 (1)" {
		t.Fatalf("duplicate folder name: %q", name)
	}
	form := url.Values{"Directory": {"."}, "CommitId": {id}, "Names": {"报告", "empty"}}
	w := f.archive(lib, form)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("archive: %d", w.Code)
	}
	z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{"empty/": nil, "报告/": nil, "报告/子目录/": nil, "报告/子目录/表格 📊.bin": append(data, "tail"...), "报告/nested/": nil, "报告/nested/empty/": nil, "报告/zero": nil}
	for _, entry := range z.File {
		reader, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		reader.Close()
		if expected, ok := want[entry.Name]; err != nil || !ok || !bytes.Equal(content, expected) {
			t.Fatalf("unexpected archive entry %q, %v", entry.Name, err)
		}
		delete(want, entry.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing %d entries", len(want))
	}
	form.Set("CommitId", first)
	if f.archive(lib, form).Code != 404 {
		t.Fatal("archive did not pin the selected version")
	}
	form.Set("Names", "../escape")
	if f.archive(lib, form).Code != 400 {
		t.Fatal("invalid archive path accepted")
	}
	form.Set("Names", strings.Repeat("x", 4<<20))
	if f.archive(lib, form).Code != 413 {
		t.Fatal("oversized archive selection not rejected")
	}
}

func TestWebFileSelectionAcrossPages(t *testing.T) {
	f := newFixture(t)
	f.login()
	lib, _ := auth.NewUserID(nil)
	if f.libraryAPI("PUT", "/"+lib, `{"Name":"pages"}`).Code != 201 {
		t.Fatal("create library")
	}
	var items []map[string]any
	for i := range 55 {
		items = append(items, map[string]any{"Path": fmt.Sprintf("%02d", i), "Size": 0, "Blocks": []string{}})
	}
	items = append(items, map[string]any{"Path": "last", "Folder": true})
	commit, _ := f.fileChange(lib, "uploads/folders", map[string]any{"Name": "src", "Directory": ".", "Mode": "create", "Items": items}, 200)
	q := map[string]any{"Action": "move", "Directory": "src", "Destination": "src/last", "CommitId": commit, "All": true, "Except": []string{"last", "01"}}
	check := func(query string, total, page int) []string {
		t.Helper()
		w := f.libraryAPI("GET", "/"+lib+"/files?"+query, "")
		var data struct {
			Directory struct {
				Total   int
				Entries []struct{ Name string }
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Directory.Total != total || len(data.Directory.Entries) != page {
			t.Fatalf("%s: status %d, total %d, entries %d", query, w.Code, data.Directory.Total, len(data.Directory.Entries))
		}
		var names []string
		for _, entry := range data.Directory.Entries {
			names = append(names, entry.Name)
		}
		return names
	}
	check("Path=src&Sort=size", 56, 50)
	if got := check("Path=src&Sort=size&FoldersOnly=1", 1, 1); got[0] != "last" {
		t.Fatalf("folder picker reused the unfiltered order: %v", got)
	}
	f.fileChange(lib, "file-actions", q, 200)
	check("Path=src", 2, 2)
	check("Path=src&FoldersOnly=1", 1, 1)
	check("Path=src/last", 54, 50)
	check("Path=src/last&Offset=50", 54, 4)
	for _, endpoint := range []string{"file-actions", "uploads/folders", "archive"} {
		r := httptest.NewRequest("POST", origin+"/v1/libraries/"+lib+"/"+endpoint, nil)
		r.AddCookie(f.cookie)
		r.Header.Set("Origin", "https://other.example")
		w := httptest.NewRecorder()
		f.config.Catalog.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s accepted cross-origin session: %d", endpoint, w.Code)
		}
	}
}
