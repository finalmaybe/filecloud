package webconsole_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/library"
	"github.com/mingming-cn/filecloud/internal/object"
)

func (f *fixture) uploadBlock(lib string, data []byte) string {
	f.t.Helper()
	r := httptest.NewRequest("POST", origin+"/v1/libraries/"+lib+"/uploads/blocks", bytes.NewReader(data))
	r.AddCookie(f.cookie)
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Filecloud-Block-Id", object.ID(data))
	w := httptest.NewRecorder()
	f.config.Catalog.ServeHTTP(w, r)
	var result struct{ Receipt string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Receipt == "" {
		f.t.Fatalf("upload block: status %d", w.Code)
	}
	return result.Receipt
}

type webUpload struct {
	Directory, Name, Mode, Version string
	Size                           int
	Blocks                         []string
}

func (f *fixture) publishUpload(lib string, q webUpload, want int) (string, string) {
	f.t.Helper()
	body, err := json.Marshal(q)
	if err != nil {
		f.t.Fatal(err)
	}
	w := f.libraryAPI("POST", "/"+lib+"/uploads", string(body))
	var result struct{ Name, CommitID, Reason string }
	if w.Code != want || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		f.t.Fatalf("publish upload: status %d, want %d", w.Code, want)
	}
	if want == 503 && result.Reason != "DAVLocked" {
		f.t.Fatal("lock conflict not identified")
	}
	if want == 200 && (result.Name == "" || !object.ValidID(result.CommitID)) {
		f.t.Fatal("missing published name or commit")
	}
	return result.Name, result.CommitID
}

func TestWebUploadOnlyPublishesCompleteVerifiedFiles(t *testing.T) {
	f := newFixture(t)
	f.login()
	user, err := f.db.FindUserByUsername(t.Context(), "observer")
	if err != nil {
		t.Fatal(err)
	}
	lib, _ := auth.NewUserID(nil)
	other, _ := auth.NewUserID(nil)
	for _, id := range []string{lib, other} {
		if f.libraryAPI("PUT", "/"+id, `{"Name":"`+id+`"}`).Code != 201 {
			t.Fatal("create empty library")
		}
	}
	full := bytes.Repeat([]byte{7}, object.MaxBlockSize)
	last := []byte("tail")
	firstReceipt := f.uploadBlock(lib, full)
	lastReceipt := f.uploadBlock(lib, last)
	q := webUpload{Directory: ".", Name: "文件.bin", Mode: "create", Size: len(full) + len(last), Blocks: []string{firstReceipt, lastReceipt}}
	f.publishUpload(other, q, 400)
	for _, blocks := range [][]string{{firstReceipt}, {firstReceipt, object.ID(last)}, {lastReceipt, firstReceipt}, {firstReceipt, firstReceipt}} {
		invalid := q
		invalid.Blocks = blocks
		f.publishUpload(lib, invalid, 400)
	}
	for _, name := range []string{"..", "a/b", "../rename", `a\b`, "CON.txt", ".filecloud-internal-test"} {
		invalid := q
		invalid.Name = name
		f.publishUpload(lib, invalid, 400)
	}
	oversized := q
	oversized.Blocks = make([]string, object.MaxFileBlocks+1)
	f.publishUpload(lib, oversized, 413)
	missing := q
	missing.Directory = "missing"
	f.publishUpload(lib, missing, 404)
	for _, id := range []string{lib, other} {
		item, err := f.db.GetLibrary(t.Context(), user.ID, id)
		if err != nil || item.HeadCommitID != nil {
			t.Fatalf("unfinished upload changed Head: %v", err)
		}
	}
	_, commit := f.publishUpload(lib, q, 200)
	file, err := f.config.Catalog.OpenSnapshotFile(t.Context(), user.ID, library.VersionTarget{LibraryID: lib, CommitID: commit, Path: q.Name})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file.Content(t.Context()))
	if err != nil || !bytes.Equal(data, append(full, last...)) {
		t.Fatalf("published multi-block file differs: %v", err)
	}
	f.publishUpload(lib, q, 412)
	q.Name, q.Size, q.Blocks = "empty", 0, []string{}
	f.publishUpload(lib, q, 200)
}

func TestWebUploadConflictsLocksAndHistory(t *testing.T) {
	d := newDrive(t)
	d.call(201, "MKCOL", "docs/", "")
	d.call(201, "PUT", "docs/report.txt", "v1")
	check := func() string {
		t.Helper()
		w := d.libraryAPI("POST", "/"+d.lib+"/uploads/check", `{"Directory":"docs","Names":["report.txt","REPORT.txt","CON","free"]}`)
		var result struct {
			Targets []struct{ Type, Version string }
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Targets) != 4 {
			t.Fatalf("preflight: status %d", w.Code)
		}
		v := result.Targets
		if !object.ValidID(v[0].Version) || v[1].Type != "File" || v[1].Version != "" || v[2].Type != "Invalid" || v[3].Type != "" {
			t.Fatal("did not distinguish replaceable file, case collision, invalid and available names")
		}
		return v[0].Version
	}
	q := webUpload{Directory: "docs", Name: "report.txt", Mode: "replace", Version: check(), Size: 2, Blocks: []string{d.uploadBlock(d.lib, []byte("v3"))}}
	etag := d.call(200, "HEAD", "docs/report.txt", "").Header().Get("ETag")
	d.call(204, "PUT", "docs/report.txt", "v2", "If-Match", etag)
	d.publishUpload(d.lib, q, 412)
	if d.call(200, "GET", "docs/report.txt", "").Body.String() != "v2" {
		t.Fatal("stale replacement changed newer version")
	}
	q.Version = check()
	lock := d.call(200, "LOCK", "docs/report.txt", lockInfo, "Depth", "0").Header().Get("Lock-Token")
	d.publishUpload(d.lib, q, 503)
	identical := q
	identical.Blocks = []string{d.uploadBlock(d.lib, []byte("v2"))}
	d.publishUpload(d.lib, identical, 503)
	d.call(204, "UNLOCK", "docs/report.txt", "", "Lock-Token", lock)
	d.call(201, "PUT", "docs/REPORT%20(1).txt", "sibling")
	copy := q
	copy.Mode, copy.Version = "keep", ""
	if name, _ := d.publishUpload(d.lib, copy, 200); name != "report (2).txt" {
		t.Fatalf("unexpected collision name: %q", name)
	}
	_, head := d.publishUpload(d.lib, q, 200)
	if d.call(200, "GET", "docs/report.txt", "").Body.String() != "v3" {
		t.Fatal("replacement not visible to DAV")
	}
	history, err := d.config.Catalog.FileHistory(t.Context(), d.owner, d.lib, head, "docs/report.txt", "")
	if err != nil || len(history.Versions) != 3 {
		t.Fatalf("expected three versions, got %d: %v", len(history.Versions), err)
	}
	q.Version = check()
	if _, same := d.publishUpload(d.lib, q, 200); same != head {
		t.Fatal("identical content created a redundant version")
	}
}

func TestWebUploadRequiresSameOriginAndBlockDigest(t *testing.T) {
	f := newFixture(t)
	f.login()
	lib, _ := auth.NewUserID(nil)
	if f.libraryAPI("PUT", "/"+lib, `{"Name":"test"}`).Code != 201 {
		t.Fatal("create library")
	}
	for _, tc := range []struct {
		source string
		want   int
	}{{"", 403}, {"https://other.example", 403}, {origin, 422}} {
		r := httptest.NewRequest("POST", origin+"/v1/libraries/"+lib+"/uploads/blocks", strings.NewReader("changed"))
		r.AddCookie(f.cookie)
		if tc.source != "" {
			r.Header.Set("Origin", tc.source)
		}
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Filecloud-Block-Id", object.ID([]byte("initial")))
		w := httptest.NewRecorder()
		f.config.Catalog.ServeHTTP(w, r)
		if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("origin %q: got %d, want %d", tc.source, w.Code, tc.want)
		}
	}
}
