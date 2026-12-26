package library

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/object"
)

func TestIndexedDiscovery(t *testing.T) {
	h, store, _ := newTestHandler(t)
	defer closeStore(t, store)
	createHeadLibrary(t, h)
	ctx := t.Context()
	const endpoint = "/v1/discover?"
	read := func(q string) indexPage {
		t.Helper()
		w := serve(h, "GET", endpoint+q, "", _ownerToken)
		assertStatusCode(t, w, 200, 0)
		var result indexPage
		decode(t, w, &result)
		if result.Items == nil || result.Indexing || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("incomplete result: %+v", result)
		}
		return result
	}
	file := func(data string) string {
		t.Helper()
		block := object.ID([]byte(data))
		if _, err := store.PutObject(ctx, _ownerID, _headLibraryID, "blocks", block, strings.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		return putMetadata(t, store, "files", fmt.Sprintf(`{"Blocks":[%q],"Size":"%d","Type":"File","Version":1}`, block, len(data)))
	}
	entry := func(name, kind, id string) string {
		return fmt.Sprintf(`{"Id":%q,"ModifiedAt":"2026-02-01T00:00:00Z","Name":%q,"Type":%q}`, id, name, kind)
	}
	dir := func(entries ...string) string {
		return putMetadata(t, store, "directories", `{"Entries":[`+strings.Join(entries, ",")+`],"Type":"Directory","Version":1}`)
	}
	shared := file("abc")
	root := func(video string) string {
		return dir(entry("a.pdf", "File", shared), entry("b.PNG", "File", shared), entry("report", "Directory",
			dir(entry("Report.MP4", "File", video), entry("track.mp3", "File", shared))))
	}
	first := putCommit(t, store, _ownerID, nil, root(file("larger")))
	publishHead(t, h, first, `"head-version-0"`, 200, 0)
	assertStatusCode(t, serve(h, "GET", endpoint+"Mode=largest", "", _ownerToken), 202, 0)
	if err := h.(*Catalog).refreshIndex(ctx); err != nil {
		t.Fatal(err)
	}
	page := read("Mode=largest&PageSize=1")
	if len(page.Items) != 1 || page.Items[0].Path != "report/Report.MP4" || page.Items[0].Size != "6" || page.NextPageToken == "" ||
		!maps.Equal(page.Categories, map[string]string{"document": "3", "image": "3", "video": "6", "audio": "3", "other": "0"}) {
		t.Fatalf("largest or logical totals: %+v", page)
	}
	const term = "Mode=search&Query=REPort&Since=2026-02-01T08:00:00.000%2B08:00"
	matches := read(term + "&PageSize=1")
	if len(matches.Items) != 1 || matches.Items[0].Type != "File" || matches.NextPageToken == "" {
		t.Fatalf("matches: %+v", matches)
	}
	folders := read(term + "&Kind=directory")
	if len(folders.Items) != 1 || folders.Items[0].Path != "report" || folders.Items[0].Type != "Directory" {
		t.Fatalf("folder match: %+v", folders)
	}
	if len(read("Mode=search&Query=report&Since=2026-02-01T00:00:01Z").Items) != 0 {
		t.Fatal("ignored modification time filter")
	}
	for _, q := range []string{"Mode=largest&Kind=directory", "Mode=largest&Kind=invalid", "Mode=search&Query=x&Since=y", "Mode=search&Query=x&Query=y", "Mode=search", "Mode=photos", "Mode=largest&PageToken=" + matches.NextPageToken, term + "&Kind=file&PageToken=" + matches.NextPageToken} {
		assertStatusCode(t, serve(h, "GET", endpoint+q, "", _ownerToken), 400, 1000)
	}
	assertStatusCode(t, serve(h, "GET", endpoint+"Mode=largest&PageToken="+page.NextPageToken, "", _otherToken), 400, 1000)

	// A different file object with an unchanged mtime must still update its size.
	second := putCommit(t, store, _ownerID, []string{first}, root(file("x")))
	publishHead(t, h, second, `"head-version-1"`, 200, 0)
	if err := h.(*Catalog).refreshIndex(ctx); err != nil {
		t.Fatal(err)
	}
	old := read("Mode=largest&PageToken=" + page.NextPageToken)
	if len(old.Items) != 3 || old.Items[0].CommitID != first || old.Categories != nil {
		t.Fatalf("continuation changed generation: %+v", old)
	}
	now := read("Mode=largest&LibraryId=" + _headLibraryID + "&Kind=video")
	if len(now.Items) != 1 || now.Items[0].Size != "1" || now.Items[0].CommitID != second || now.Categories != nil {
		t.Fatalf("missed same-time change: %+v", now)
	}
	if read("Mode=largest").Categories["video"] != "1" {
		t.Fatal("old sizes counted in live totals")
	}
}
