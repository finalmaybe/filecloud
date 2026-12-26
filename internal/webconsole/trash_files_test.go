package webconsole_test

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestWebTrashFilesAtomic(t *testing.T) {
	d := newDrive(t)
	ctx := t.Context()
	head := func() storage.Library {
		t.Helper()
		lib, err := d.db.GetLibrary(ctx, d.owner, d.lib)
		if err != nil || lib.HeadCommitID == nil {
			t.Fatalf("read Head: %+v, %v", lib, err)
		}
		return lib
	}
	d.call(201, "MKCOL", "A/", "")
	d.call(201, "MKCOL", "A/nested/", "")
	d.call(201, "MKCOL", "B/", "")
	d.call(201, "PUT", "A/a.txt", "v1")
	previous := *head().HeadCommitID
	d.call(201, "PUT", "A/nested/child.txt", "child")
	d.call(201, "PUT", "B/a.txt", "beta")
	d.call(201, "PUT", "root.txt", "root file")
	d.call(201, "PUT", "B/keep.txt", "keep file")
	tag := d.call(200, "HEAD", "A/a.txt", "").Header().Get("ETag")
	d.call(204, "PUT", "A/a.txt", "v2", "If-Match", tag)
	old := head()
	for _, p := range []string{"A/a.txt", "B/a.txt", "B/keep.txt"} {
		if w := d.libraryAPI("POST", "/"+d.lib+"/marks", fmt.Sprintf(`{"Path":%q,"Favorite":true}`, p)); w.Code != 200 {
			t.Fatalf("mark %s: %d %s", p, w.Code, w.Body)
		}
	}
	removedLink := issuePublicLink(t, d, "A/a.txt", "", false)
	keepLink := issuePublicLink(t, d, "B/keep.txt", "", false)
	paths := []string{"A/nested/child.txt", "B/a.txt", "root.txt", "A/a.txt"}

	crossOrigin := httptest.NewRequest("POST", origin+"/v1/libraries/"+d.lib+"/trash-files",
		strings.NewReader(fmt.Sprintf(`{"CommitId":%q,"Paths":["A/a.txt"]}`, *old.HeadCommitID)))
	crossOrigin.AddCookie(d.cookie)
	crossOrigin.Header.Set("Origin", "https://other.example")
	crossOrigin.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.config.Catalog.ServeHTTP(w, crossOrigin)
	if w.Code != 403 {
		t.Fatalf("cross-origin POST: %d %s", w.Code, w.Body)
	}

	remove := func(commit string, paths []string, want int) string {
		t.Helper()
		id, _ := d.fileChange(d.lib, "trash-files", map[string]any{"CommitId": commit, "Paths": paths}, want)
		return id
	}
	remove(previous, paths, 412)
	remove(*old.HeadCommitID, []string{"A/a.txt", "B/nothing.txt"}, 404)
	remove(*old.HeadCommitID, []string{"A/a.txt", "B"}, 400)
	lock := d.call(200, "LOCK", "B/a.txt", lockInfo, "Depth", "0").Header().Get("Lock-Token")
	remove(*old.HeadCommitID, paths, 503)
	d.call(204, "UNLOCK", "B/a.txt", "", "Lock-Token", lock)
	if current := head(); *current.HeadCommitID != *old.HeadCommitID || current.HeadVersion != old.HeadVersion {
		t.Fatal("rejected batch changed Head")
	}
	if trash, err := d.config.Catalog.ListTrash(ctx, d.owner, d.lib, 0); err != nil || len(trash) != 0 {
		t.Fatalf("rejected batch changed trash: %v, %v", trash, err)
	}
	if marks, err := d.db.FileMarks(ctx, d.owner, d.lib); err != nil || len(marks) != 3 {
		t.Fatalf("rejected batch changed marks: %v, %v", marks, err)
	}
	if w := d.req("POST", removedLink, url.Values{}); w.Code != 200 || w.Body.String() != "v2" {
		t.Fatalf("rejected batch changed share: %d %s", w.Code, w.Body)
	}

	d.now = d.now.Add(time.Minute)
	commit := remove(*old.HeadCommitID, paths, 200)
	remove(*old.HeadCommitID, paths, 412)
	if current := head(); *current.HeadCommitID != commit || current.HeadVersion != old.HeadVersion+1 {
		t.Fatal("batch did not publish exactly one Head")
	}
	for _, p := range paths {
		d.call(404, "GET", p, "")
	}
	for _, p := range []string{"A/", "A/nested/", "B/"} {
		d.call(207, "PROPFIND", p, "", "Depth", "0")
	}
	if w := d.call(200, "GET", "B/keep.txt", ""); w.Body.String() != "keep file" {
		t.Fatal("unselected file changed")
	}
	trash, err := d.config.Catalog.ListTrash(ctx, d.owner, d.lib, 0)
	if err != nil || len(trash) != len(paths) {
		t.Fatalf("trash entries: %v, %v", trash, err)
	}
	byPath := make(map[string]int64, len(trash))
	for _, item := range trash {
		if item.Source != *old.HeadCommitID || item.Kind != "File" {
			t.Fatalf("unexpected trash entry: %+v", item)
		}
		byPath[item.Path] = item.ID
	}
	for _, p := range paths {
		if byPath[p] == 0 {
			t.Fatalf("%s missing in trash", p)
		}
	}
	marks, err := d.db.FileMarks(ctx, d.owner, d.lib)
	if err != nil || len(marks) != 1 || marks[0].Path != "B/keep.txt" || !marks[0].Favorite {
		t.Fatalf("batch did not clear only deleted file marks: %v, %v", marks, err)
	}
	if w := d.req("POST", removedLink, url.Values{}); w.Code != 404 {
		t.Fatalf("deleted path's share is still active: %d", w.Code)
	}
	if w := d.req("POST", keepLink, url.Values{}); w.Code != 200 || w.Body.String() != "keep file" {
		t.Fatalf("surviving path's share changed: %d %s", w.Code, w.Body)
	}
	if err := d.config.Catalog.RestoreTrash(ctx, d.owner, d.lib, byPath["A/a.txt"], ""); err != nil {
		t.Fatal(err)
	}
	archived, err := d.db.ArchivedAtPath(ctx, d.owner, d.lib, "A/a.txt", []string{previous, *old.HeadCommitID}, d.now)
	if err != nil || len(archived) != 2 || archived[previous].FileID == archived[*old.HeadCommitID].FileID {
		t.Fatalf("file revisions not archived: %v, %v", archived, err)
	}
}
