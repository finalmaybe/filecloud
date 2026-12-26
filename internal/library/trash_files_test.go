package library

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
)

func TestTrashFilesRequestValidationAndLimit(t *testing.T) {
	h, store, now := newTestHandler(t)
	defer closeStore(t, store)
	createHeadLibrary(t, h)
	c := h.(*Catalog)
	const endpoint = "/v1/libraries/" + _headLibraryID + "/trash-files"
	emptyFile := putMetadata(t, store, "files", string(object.File{}.Bytes()))
	stamp := now.UTC().Format(time.RFC3339)
	var folders []object.DirectoryEntry
	var paths []string
	// Exercise a full batch of path strings that expand when JSON-escaped.
	stem := strings.Repeat("&", 200)
	for _, prefix := range []string{"A", "B"} {
		folder := prefix + stem
		var entries []object.DirectoryEntry
		for i := range 500 {
			name := fmt.Sprintf("%s%03d.txt", stem, i)
			entries = append(entries, object.DirectoryEntry{Name: name, Type: "File", ID: emptyFile, ModifiedAt: stamp})
			paths = append(paths, folder+"/"+name)
		}
		id := putMetadata(t, store, "directories", string(object.Directory{Entries: entries}.Bytes()))
		folders = append(folders, object.DirectoryEntry{Name: folder, Type: "Directory", ID: id, ModifiedAt: stamp})
	}
	root := putMetadata(t, store, "directories", string(object.Directory{Entries: folders}.Bytes()))
	head := putCommit(t, store, _ownerID, nil, root)
	publishHead(t, h, head, headETag(0), 200, 0)

	request := func(token, body string, status, code int) {
		t.Helper()
		assertStatusCode(t, serve(h, "POST", endpoint, body, token), status, code)
	}
	body := func(commit string, paths []string) string {
		t.Helper()
		data, err := json.Marshal(map[string]any{"CommitId": commit, "Paths": paths})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	one := body(head, paths[:1])
	request("", one, 401, 1001)
	request(_otherToken, one, 404, 2000)
	request(_ownerToken, body(object.ID([]byte("stale")), paths[:1]), 412, 3002)
	for _, invalid := range []string{
		`{}`, one + `{}`, strings.TrimSuffix(one, "}") + `,"LibraryId":"elsewhere"}`,
		body("", paths[:1]), body("bad", paths[:1]), body(head, nil), body(head, []string{}),
		fmt.Sprintf(`{"CommitId":%q,"Paths":[null]}`, head),
		fmt.Sprintf(`{"CommitId":%q,"Paths":[1]}`, head),
		body(head, []string{paths[0], paths[0]}),
		body(head, []string{""}), body(head, []string{"."}), body(head, []string{"/A/000.txt"}),
		body(head, []string{"A//000.txt"}), body(head, []string{"A/../B/000.txt"}), body(head, []string{`A\000.txt`}),
		body(head, []string{paths[0], folders[1].Name}),
	} {
		request(_ownerToken, invalid, 400, 1000)
	}
	request(_ownerToken, body(head, append(paths, "B/overflow.txt")), 413, 3005)
	request(_ownerToken, body(head, []string{paths[0], folders[1].Name + "/missing.txt"}), 404, 2000)
	request(_ownerToken, body(head, []string{paths[0], paths[500] + "/child"}), 404, 2000)
	assertCurrentHead(t, h, head, headETag(1))
	if entries, err := c.ListTrash(t.Context(), _ownerID, _headLibraryID, 0); err != nil || len(entries) != 0 {
		t.Fatalf("rejected requests left %d trash entries: %v", len(entries), err)
	}

	response := serve(h, "POST", endpoint, body(head, paths), _ownerToken)
	assertStatusCode(t, response, 200, 0)
	var got struct {
		CommitID string `json:"CommitId"`
	}
	decode(t, response, &got)
	if !object.ValidID(got.CommitID) || got.CommitID == head {
		t.Fatalf("invalid new Head: %q", got.CommitID)
	}
	assertCurrentHead(t, h, got.CommitID, headETag(2))
	commit, err := c.core.readHistoryCommitObject(t.Context(), _ownerID, _headLibraryID, got.CommitID)
	if err != nil || len(commit.Parents) != 1 || commit.Parents[0] != head {
		t.Fatalf("new commit parents = %v, want [%s]: %v", commit.Parents, head, err)
	}
	for _, folder := range folders {
		entry, err := c.pathEntry(t.Context(), _ownerID, _headLibraryID, commit.Root, folder.Name)
		if err != nil || entry.Type != "Directory" || entry.ID != object.ID(object.Directory{}.Bytes()) {
			t.Fatalf("folder %s not preserved and emptied: %+v, %v", folder.Name, entry, err)
		}
	}
}
