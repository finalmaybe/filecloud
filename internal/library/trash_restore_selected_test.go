package library

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
)

func TestRestoreSelectedTrashAPIVersions(t *testing.T) {
	h, s, now := newTestHandler(t)
	defer closeStore(t, s)
	c := h.(*Catalog)
	ctx := t.Context()
	const lib = _headLibraryID
	const base = "/v1/libraries/" + lib
	assertStatusCode(t, serve(h, "PUT", base, `{"Name":"bin"}`, _ownerToken), 201, 0)
	var commits []string
	for i, content := range []string{"one", "two", "three"} {
		block := object.ID([]byte(content))
		if _, err := s.PutObject(ctx, _ownerID, lib, "blocks", block, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		file := putMetadata(t, s, "files", string((object.File{Size: int64(len(content)), Blocks: []string{block}}).Bytes()))
		root := putMetadata(t, s, "directories", string((object.Directory{Entries: []object.DirectoryEntry{{Name: "doc", Type: "File", ID: file, ModifiedAt: now.UTC().Truncate(time.Second).Format(time.RFC3339)}}}).Bytes()))
		var parents []string
		if i > 0 {
			parents = []string{commits[i-1]}
		}
		commit := putCommit(t, s, _ownerID, parents, root)
		publishHead(t, h, commit, headETag(int64(i)), 200, 0)
		commits = append(commits, commit)
	}
	for _, id := range commits[:2] {
		if err := c.DeleteFileVersion(ctx, _ownerID, VersionTarget{LibraryID: lib, CommitID: id, Path: "doc"}, commits[2]); err != nil {
			t.Fatal(err)
		}
	}
	items, err := c.ListTrash(ctx, _ownerID, lib, 0)
	if err != nil || len(items) != 2 {
		t.Fatalf("trash: %v, %v", items, err)
	}
	req := func(token, body string, status, code int) {
		t.Helper()
		assertStatusCode(t, serve(h, "POST", base+"/trash/restore", body, token), status, code)
	}
	body := fmt.Sprintf(`{"IDs":[%d,%d]}`, items[0].ID, items[1].ID)
	req("", body, 401, 1001)
	req(_otherToken, body, 404, 2000)
	req(_ownerToken, `{"IDs":[]}`, 400, 1000)
	req(_ownerToken, fmt.Sprintf(`{"IDs":[%d,999999]}`, items[0].ID), 404, 2000)
	req(_ownerToken, body, 204, 0)
	req(_ownerToken, body, 404, 2000)
	assertCurrentHead(t, h, commits[2], headETag(3))
	for _, id := range commits[:2] {
		if _, err := c.OpenFileVersion(ctx, _ownerID, VersionTarget{LibraryID: lib, CommitID: id, Path: "doc"}); err != nil {
			t.Fatal(err)
		}
	}
}
