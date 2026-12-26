package library

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestPhotoTimeline(t *testing.T) {
	h, s, now := newTestHandler(t)
	defer closeStore(t, s)
	c := h.(*Catalog)
	ctx := t.Context()
	const otherLib = "91234567-89ab-4def-8123-456789abcdef"
	const endpoint = "/v1/photos?"
	read := func(query string, names ...string) photoPage {
		t.Helper()
		w := serve(h, "GET", endpoint+query, "", _ownerToken)
		assertStatusCode(t, w, 200, 0)
		var page photoPage
		decode(t, w, &page)
		if page.Photos == nil || len(page.Photos) != len(names) {
			t.Fatalf("photos = %+v, want %v", page.Photos, names)
		}
		for i, name := range names {
			if page.Photos[i].Path != name {
				t.Fatalf("photo %d = %+v, want %s", i, page.Photos[i], name)
			}
		}
		return page
	}
	index := func() {
		t.Helper()
		if err := c.refreshIndex(ctx); err != nil {
			t.Fatal(err)
		}
	}
	read("")
	createHeadLibrary(t, h)
	assertStatusCode(t, serve(h, "PUT", "/v1/libraries/"+otherLib, `{"Name":"生活"}`, _ownerToken), 201, 0)
	const old = "相册/Å_1%.JPG"
	const nested = "相册/子目录/风景.webp"
	const add = `{"Directory":".","Name":"相册","Mode":"create","Items":[{"Path":"Å_1%.JPG","Size":0,"Blocks":[]},{"Path":"子目录/风景.webp","Size":0,"Blocks":[]},{"Path":"folder.png","Folder":true},{"Path":"note.png.txt","Size":0,"Blocks":[]}]}`
	for _, lib := range []string{_headLibraryID, otherLib} {
		assertStatusCode(t, serve(h, "POST", "/v1/libraries/"+lib+"/uploads/folders", add, _ownerToken), 200, 0)
	}
	pending := serve(h, "GET", endpoint, "", _ownerToken)
	assertStatusCode(t, pending, 202, 0)
	var waiting photoPage
	decode(t, pending, &waiting)
	if !waiting.Indexing || pending.Header().Get("Retry-After") == "" {
		t.Fatal("unindexed libraries were presented as a complete album")
	}
	index()
	first := read("PageSize=1", nested)
	if first.NextPageToken == "" || first.Photos[0].LibraryID != otherLib || first.Photos[0].LibraryName != "生活" {
		t.Fatal("unstable ordering for equal times", first.Photos)
	}
	cursor := "PageToken=" + first.NextPageToken
	read("LibraryId="+_headLibraryID+"&Query="+url.QueryEscape("A\u030a_1%.jpg"), old)
	read("Query=%25", old, old)
	read("Query=" + url.QueryEscape("相册"))
	for _, q := range []string{cursor + "&Query=x", cursor + "&LibraryId=" + otherLib, cursor + "x", "Query=a&Query=b", "PageSize=0"} {
		assertStatusCode(t, serve(h, "GET", endpoint+q, "", _ownerToken), 400, 1000)
	}
	assertStatusCode(t, serve(h, "GET", endpoint, "", ""), 401, 1001)
	assertStatusCode(t, serve(h, "GET", endpoint+cursor, "", _otherToken), 400, 1000)
	assertStatusCode(t, serve(h, "GET", endpoint+"LibraryId="+otherLib, "", _otherToken), 404, 2000)
	var foreign photoPage
	decode(t, serve(h, "GET", endpoint, "", _otherToken), &foreign)
	if foreign.Photos == nil || len(foreign.Photos) != 0 {
		t.Fatal("album leaked to another account")
	}

	// Move a whole subtree, then publish a newer file in the other library.
	move := fmt.Sprintf(`{"Action":"rename","Directory":".","Names":["相册"],"Name":"新目录","CommitId":%q}`, first.Photos[0].CommitID)
	assertStatusCode(t, serve(h, "POST", "/v1/libraries/"+otherLib+"/file-actions", move, _ownerToken), 200, 0)
	current := now.Add(time.Minute)
	c.core.now = func() time.Time { return current }
	const newFile = `{"Directory":".","Name":"最新","Mode":"create","Items":[{"Path":"a.gif","Size":0,"Blocks":[]}]}`
	assertStatusCode(t, serve(h, "POST", "/v1/libraries/"+_headLibraryID+"/uploads/folders", newFile, _ownerToken), 200, 0)
	index()
	last := read(cursor, old, nested, old)
	if last.NextPageToken != "" || last.Photos[0].CommitID != first.Photos[0].CommitID {
		t.Fatal("pagination switched snapshots")
	}
	fresh := read("", "最新/a.gif", "新目录/子目录/风景.webp", "新目录/Å_1%.JPG", nested, old)
	if fresh.Photos[4].CommitID == last.Photos[2].CommitID || fresh.Photos[4].CommitID != fresh.Photos[0].CommitID {
		t.Fatal("unchanged subtree did not use the new Head")
	}
	if err := s.TrashLibrary(ctx, _ownerID, otherLib, "生活", 2, current); err != nil {
		t.Fatal(err)
	}
	read(cursor, nested, old)
	read("", "最新/a.gif", nested, old)
	if err := s.RestoreLibrary(ctx, _ownerID, otherLib, current); err != nil {
		t.Fatal(err)
	}
	read("LibraryId="+otherLib, "新目录/子目录/风景.webp", "新目录/Å_1%.JPG")
	current = now.Add(_pageTokenLifetime)
	assertStatusCode(t, serve(h, "GET", endpoint+cursor, "", _ownerToken), 410, 2001)
	if err := s.PruneIndex(ctx, current); err != nil {
		t.Fatal(err)
	}
	read("", "最新/a.gif", "新目录/子目录/风景.webp", "新目录/Å_1%.JPG", nested, old)
}

func TestPhotoIndexRecovery(t *testing.T) {
	h, s, now := newTestHandler(t)
	defer closeStore(t, s)
	ctx := t.Context()
	c := h.(*Catalog)
	createHeadLibrary(t, h)
	file := putMetadata(t, s, "files", `{"Blocks":[],"Size":"0","Type":"File","Version":1}`)
	entry := func(name string, day int) string {
		return fmt.Sprintf(`{"Id":%q,"ModifiedAt":"2026-01-%02dT00:00:00Z","Name":%q,"Type":"File"}`, file, day, name)
	}
	root := func(files ...string) string {
		return putMetadata(t, s, "directories", `{"Entries":[`+strings.Join(files, ",")+`],"Type":"Directory","Version":1}`)
	}
	firstRoot := root(entry("a.jpg", 1), entry("b.png", 2))
	first := putCommit(t, s, _ownerID, nil, firstRoot)
	publishHead(t, h, first, `"head-version-0"`, 200, 0)
	if err := c.refreshIndex(ctx); err != nil {
		t.Fatal(err)
	}
	secondRoot := root(entry("a.jpg", 3), entry("c.jpeg", 2))
	second := putCommit(t, s, _ownerID, []string{first}, secondRoot)
	publishHead(t, h, second, `"head-version-1"`, 200, 0)
	jobs, err := s.IndexJobs(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	if err := c.refreshIndex(ctx); err != nil {
		t.Fatal(err)
	}
	var page photoPage
	decode(t, serve(h, "GET", "/v1/photos", "", _ownerToken), &page)
	if len(page.Photos) != 2 || page.Photos[0].Path != "a.jpg" || page.Photos[1].Path != "c.jpeg" {
		t.Fatal("changed timestamp or deletion missed", page.Photos)
	}
	third := putCommit(t, s, _ownerID, []string{second}, root(entry("d.png", 4)))
	publishHead(t, h, third, `"head-version-2"`, 200, 0)
	if err := s.ApplyIndexChanges(ctx, jobs[0], secondRoot, storage.IndexChange{}, now); !errors.Is(err, storage.ErrHeadConflict) {
		t.Fatal("accepted stale scan", err)
	}
	// Simulate GC between an offline publication and the next backfill.
	f, _, err := s.GetObject(ctx, _ownerID, _headLibraryID, "directories", secondRoot)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Remove(f.Name()); err != nil {
		t.Fatal(err)
	}
	stop := c.StartFileIndexer(ctx)
	defer stop()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		w := serve(h, "GET", "/v1/photos", "", _ownerToken)
		if w.Code == 202 && time.Now().Before(deadline) {
			continue
		}
		assertStatusCode(t, w, 200, 0)
		decode(t, w, &page)
		if len(page.Photos) != 1 || page.Photos[0].Path != "d.png" || page.Photos[0].CommitID != third {
			t.Fatal("index was not rebuilt", page.Photos)
		}
		break
	}
}
