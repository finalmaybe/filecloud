package webconsole_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/library"
	"github.com/mingming-cn/filecloud/internal/object"
)

type blockProof struct {
	BlockID string `json:"BlockId"`
	Size    int
	Proof   string
}

func (f *fixture) challenge(lib string) string {
	f.t.Helper()
	w := f.libraryAPI("POST", "/"+lib+"/uploads/check", `{"Directory":".","Names":["new.bin"]}`)
	var result struct{ Challenge string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Challenge == "" {
		f.t.Fatalf("preflight challenge: status %d", w.Code)
	}
	return result.Challenge
}

func (f *fixture) reuse(lib, challenge string, want int, blocks ...blockProof) []string {
	f.t.Helper()
	data, err := json.Marshal(map[string]any{"Challenge": challenge, "Blocks": blocks})
	if err != nil {
		f.t.Fatal(err)
	}
	w := f.libraryAPI("POST", "/"+lib+"/uploads/reuse", string(data))
	var result struct{ Receipts []string }
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
		want == 200 && len(result.Receipts) != len(blocks) || want != 200 && len(result.Receipts) != 0 {
		f.t.Fatalf("reuse: status %d, want %d; %d receipts", w.Code, want, len(result.Receipts))
	}
	return result.Receipts
}

func TestWebUploadResumesWithFreshProofs(t *testing.T) {
	f := newFixture(t)
	f.login()
	user, err := f.db.FindUserByUsername(t.Context(), "observer")
	if err != nil {
		t.Fatal(err)
	}
	lib, _ := auth.NewUserID(nil)
	if f.libraryAPI("PUT", "/"+lib, `{"Name":"resume"}`).Code != 201 {
		t.Fatal("create library")
	}
	first := bytes.Repeat([]byte{3}, object.MaxBlockSize)
	tail := []byte("tail")
	oldChallenge := f.challenge(lib)
	oldReceipt := f.uploadBlock(lib, first)
	// A restarted handler has a fresh key. Only the stored bytes survive.
	f.config.Catalog, err = library.NewHandler(f.db, nil, library.Config{BrowserOrigin: browserOrigin(t, origin), Now: func() time.Time { return f.now }})
	if err != nil {
		t.Fatal(err)
	}
	challenge := f.challenge(lib)
	block := blockProof{object.ID(first), len(first), object.ID(append([]byte(challenge), first...))}
	missing := blockProof{object.ID(tail), len(tail), object.ID(append([]byte(challenge), tail...))}
	f.reuse(lib, oldChallenge, 400, block)
	f.publishUpload(lib, webUpload{Directory: ".", Name: "old", Mode: "create", Size: len(first), Blocks: []string{oldReceipt}}, 400)
	receipts := f.reuse(lib, challenge, 200, block, missing)
	if receipts[0] == "" || receipts[1] != "" {
		t.Fatal("expected only the previously stored block to be reusable")
	}
	if l, err := f.db.GetLibrary(t.Context(), user.ID, lib); err != nil || l.HeadCommitID != nil {
		t.Fatal("resumption exposed a partial file")
	}
	receipts[1] = f.uploadBlock(lib, tail)
	q := webUpload{Directory: ".", Name: "new.bin", Mode: "create", Size: len(first) + len(tail), Blocks: receipts}
	_, commit := f.publishUpload(lib, q, 200)
	file, err := f.config.Catalog.OpenSnapshotFile(t.Context(), user.ID, library.VersionTarget{LibraryID: lib, CommitID: commit, Path: q.Name})
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(file.Content(t.Context()))
	if err != nil || !bytes.Equal(content, append(first, tail...)) {
		t.Fatal("resumed bytes differ")
	}
}

func TestWebUploadReuseRequiresContentAndScope(t *testing.T) {
	d := newDrive(t)
	other, _ := auth.NewUserID(nil)
	if d.libraryAPI("PUT", "/"+other, `{"Name":"other"}`).Code != 201 {
		t.Fatal("create second library")
	}
	data := []byte("from another client")
	d.call(201, "PUT", "source", string(data))
	challenge := d.challenge(d.lib)
	b := blockProof{object.ID(data), len(data), object.ID(append([]byte(challenge), data...))}
	d.reuse(other, challenge, 400, b)
	d.reuse(d.lib, challenge, 413, make([]blockProof, 33)...)
	d.reuse(d.lib, challenge, 400, b, blockProof{b.BlockID, object.MaxBlockSize + 1, b.Proof})
	for _, originHeader := range []string{"", "https://other.example"} {
		r := httptest.NewRequest("POST", origin+"/v1/libraries/"+d.lib+"/uploads/reuse", strings.NewReader(`{}`))
		r.AddCookie(d.cookie)
		r.Header.Set("Origin", originHeader)
		w := httptest.NewRecorder()
		d.config.Catalog.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("unexpected origin status %d", w.Code)
		}
	}
	f, _, err := d.db.GetObject(t.Context(), d.owner, d.lib, "blocks", b.BlockID)
	if err != nil {
		t.Fatal(err)
	}
	path := f.Name()
	f.Close()
	aged := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, aged, aged); err != nil {
		t.Fatal(err)
	}
	bad := d.reuse(d.lib, challenge, 200, blockProof{b.BlockID, b.Size, b.BlockID},
		blockProof{b.BlockID, b.Size, object.ID([]byte(challenge + b.BlockID))}, blockProof{b.BlockID, b.Size - 1, b.Proof})
	if strings.Join(bad, "") != "" || d.reuse(d.lib, d.challenge(d.lib), 200, b)[0] != "" {
		t.Fatal("accepted a hash alone, wrong size or stale proof")
	}
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(aged) {
		t.Fatal("failed proof renewed GC grace")
	}
	receipts := d.reuse(d.lib, challenge, 200, b)
	if info, err := os.Stat(path); err != nil || !info.ModTime().After(aged) {
		t.Fatal("valid proof did not renew GC grace")
	}
	q := webUpload{Directory: ".", Name: "copy", Mode: "create", Size: b.Size, Blocks: receipts}
	d.publishUpload(other, q, 400)
	d.publishUpload(d.lib, q, 200)
	if d.call(200, "GET", "copy", "").Body.String() != string(data) {
		t.Fatal("reused another client's block incorrectly")
	}
	corrupt := bytes.Repeat([]byte{'x'}, b.Size)
	if err := os.WriteFile(path, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	b.Proof = object.ID(append([]byte(challenge), corrupt...))
	if d.reuse(d.lib, challenge, 200, b)[0] != "" {
		t.Fatal("issued receipt for a corrupt block with matching proof but wrong ID")
	}
}
