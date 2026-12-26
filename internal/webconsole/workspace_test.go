package webconsole_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

func issuePublicLink(t *testing.T, d *drive, file, secret string, collect bool) string {
	t.Helper()
	l, err := d.db.GetLibrary(t.Context(), d.owner, d.lib)
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"path": {file}}
	if collect {
		q.Set("collect", "1")
	} else {
		q.Set("commit", *l.HeadCommitID)
	}
	w := d.req("POST", "/libraries/"+d.lib+"/link?"+q.Encode(), url.Values{"days": {"1"}, "password": {secret}})
	key := regexp.MustCompile(`/s/[A-Z2-7]+`).FindString(w.Body.String())
	if w.Code != 201 || key == "" {
		t.Fatalf("issue link: %d", w.Code)
	}
	return key
}

func TestWorkspacePublicSnapshotAndRevocation(t *testing.T) {
	d := newDrive(t)
	d.call(201, "MKCOL", "work/", "")
	d.call(201, "PUT", "work/report.txt", "first")
	d.call(201, "PUT", "outside.txt", "private")
	file := issuePublicLink(t, d, "work/report.txt", "pass123", false)
	folder := issuePublicLink(t, d, "work", "", false)
	etag := d.call(200, "HEAD", "work/report.txt", "").Header().Get("ETag")
	d.call(204, "PUT", "work/report.txt", "second", "If-Match", etag)
	session := d.cookie
	d.cookie = nil
	if w := d.req("GET", file, nil); w.Code != 200 || strings.Contains(w.Body.String(), "report.txt") {
		t.Fatal("locked link disclosed filename")
	}
	if w := d.req("POST", file, url.Values{"password": {"bad-password"}}); w.Code != 403 {
		t.Fatalf("password rejected: %d", w.Code)
	}
	if w := d.req("POST", file+"?path=outside.txt", url.Values{"password": {"pass123"}}); w.Code != 200 || w.Body.String() != "first" {
		t.Fatalf("expected fixed file, got %d", w.Code)
	}
	w := d.req("POST", folder, url.Values{})
	z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatalf("folder zip %d: %v", w.Code, err)
	}
	var found bool
	for _, item := range z.File {
		if !strings.HasPrefix(item.Name, "work/") {
			t.Fatal("entry outside share")
		}
		if item.Name == "work/report.txt" {
			r, err := item.Open()
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(r)
			r.Close()
			if err != nil || string(data) != "first" {
				t.Fatal("invalid folder share content")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("missing file")
	}
	d.cookie = session
	links, err := d.db.UserLinks(t.Context(), d.owner)
	if err != nil || len(links) != 2 {
		t.Fatal("missing links", err)
	}
	for _, link := range links {
		if link.Downloads != 1 || link.LastViewed == 0 || (link.Kind == "File" && link.Views != 1) {
			t.Fatalf("unexpected %s counters: %d downloads, %d views", link.Kind, link.Downloads, link.Views)
		}
		if _, err := d.db.LookupLink(t.Context(), link.ID, time.Unix(link.Expires, 0)); !errors.Is(err, storage.ErrLibraryNotFound) {
			t.Fatal("expired link accepted")
		}
		if err := d.db.RevokeLink(t.Context(), "other", link.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := d.db.LookupLink(t.Context(), link.ID, time.Now()); err != nil {
			t.Fatal("another user revoked a link")
		}
		if d.req("POST", "/links/"+link.ID+"/revoke", url.Values{}).Code != 303 {
			t.Fatal("revoke")
		}
	}
	if w := d.req("POST", file, url.Values{"password": {"pass123"}}); w.Code != 404 {
		t.Fatal("revoked link still active")
	}
}

func TestWorkspaceDiscovery(t *testing.T) {
	d := newDrive(t)
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 768, 384))); err != nil {
		t.Fatal(err)
	}
	d.call(201, "MKCOL", "photos/", "")
	d.call(201, "PUT", "photos/a.png", buf.String())
	base := "/" + d.lib
	lib, err := d.db.GetLibrary(t.Context(), d.owner, d.lib)
	if err != nil {
		t.Fatal(err)
	}
	commit := *lib.HeadCommitID
	set := func(target, appearance string) int {
		return d.libraryAPI("POST", base+"/marks", fmt.Sprintf(`{"Path":%q,"Appearance":%q,"CommitId":%q}`, target, appearance, commit)).Code
	}
	if set("photos/a.png", "green:work") != 404 || set("photos", "bogus") != 400 || set("photos", "purple:star") != 200 {
		t.Fatal("folder appearance validation")
	}
	d.call(201, "PUT", "photos/b.png", "not a photo")
	if set("photos", "") != 412 {
		t.Fatal("changed stale appearance")
	}
	thumb := base + "/thumbnail?Path=photos/a.png&CommitId=" + commit
	w := d.libraryAPI("GET", thumb, "")
	cfg, err := jpeg.DecodeConfig(w.Body)
	if w.Code != 200 || err != nil || cfg.Width != 384 || cfg.Height != 192 {
		t.Fatalf("thumbnail %d: %+v %v", w.Code, cfg, err)
	}
	if got := d.libraryAPI("GET", strings.Replace(thumb, "a.png", "b.png", 1), "").Code; got != 404 {
		t.Fatalf("snapshot isolation: %d", got)
	}
	w = d.libraryAPI("GET", base+"/space", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Versions":2`) {
		t.Fatalf("space %d: %s", w.Code, w.Body)
	}
	latest, err := d.db.GetLibrary(t.Context(), d.owner, d.lib)
	if err != nil {
		t.Fatal(err)
	}
	if w := d.libraryAPI("POST", base+"/file-actions", fmt.Sprintf(`{"Action":"delete","Directory":".","Names":["photos"],"CommitId":%q}`, *latest.HeadCommitID)); w.Code != 200 {
		t.Fatal("delete folder", w.Code)
	}
	d.call(201, "MKCOL", "photos/", "")
	if w := d.libraryAPI("GET", base+"/marks", ""); w.Code != 200 || strings.Contains(w.Body.String(), "purple:star") {
		t.Fatal("recreated folder inherited old appearance")
	}
	d.config.AdminUsers = []string{"observer"}
	d.mount()
	other := url.Values{"username": {"second"}, "password": {d.pass}}
	if d.req("POST", "/accounts/create", other).Code != 303 {
		t.Fatal("create second account")
	}
	d.cookie = d.req("POST", "/login", other).Result().Cookies()[0]
	for _, endpoint := range []string{thumb, base + "/space", base + "/marks?Path=photos"} {
		if w := d.libraryAPI("GET", endpoint, ""); w.Code != 404 {
			t.Fatalf("foreign library discovery status %d", w.Code)
		}
	}
}

func TestWorkspaceLinkExpiry(t *testing.T) {
	d := newDrive(t)
	d.call(201, "PUT", "notes.txt", "original")
	address := issuePublicLink(t, d, "notes.txt", "pass123", false)
	d.mount()
	page := d.req("GET", "/links", nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), origin+address) {
		t.Fatal("link did not survive Web restart")
	}
	links, err := d.db.UserLinks(t.Context(), d.owner)
	if err != nil || len(links) != 1 {
		t.Fatal("missing link", err)
	}
	id := links[0].ID
	change := func(expires int64) int {
		return d.req("POST", "/links/"+id+"/expiry", url.Values{"expires": {strconv.FormatInt(expires, 10)}}).Code
	}
	now := time.Now()
	for _, invalid := range []int64{now.Unix() - 1, now.Add(366 * 24 * time.Hour).Unix()} {
		if change(invalid) != 400 {
			t.Fatal("accepted invalid expiration")
		}
	}
	if err := d.db.SetLinkExpiry(t.Context(), "other", id, now.Unix()); !errors.Is(err, storage.ErrLibraryNotFound) {
		t.Fatal("other user could change expiration", err)
	}
	for _, expires := range []time.Time{now.Add(time.Hour), now.Add(48 * time.Hour)} {
		if change(expires.Unix()) != 303 {
			t.Fatal("expiry change failed")
		}
		if _, err := d.db.LookupLink(t.Context(), id, expires.Add(-time.Second)); err != nil {
			t.Fatal("link unavailable before new deadline", err)
		}
		if _, err := d.db.LookupLink(t.Context(), id, expires); !errors.Is(err, storage.ErrLibraryNotFound) {
			t.Fatal("link still active at new deadline")
		}
		if w := d.req("POST", address, url.Values{"password": {"pass123"}}); w.Code != 200 || w.Body.String() != "original" {
			t.Fatal("changed URL, password or snapshot after editing expiry")
		}
	}
	if w := d.req("POST", address, url.Values{}); w.Code != 403 {
		t.Fatal("editing expiry removed password protection")
	}
	// Change the signature but leave the record ID intact.
	tampered := []byte(address)
	i := len(tampered) - 2
	if tampered[i] == 'A' {
		tampered[i] = 'B'
	} else {
		tampered[i] = 'A'
	}
	if d.req("GET", string(tampered), nil).Code != 404 {
		t.Fatal("accepted an invalid signature")
	}
}

func TestWorkspaceLegacyLinkRenewal(t *testing.T) {
	d := newDrive(t)
	d.call(201, "PUT", "notes.txt", "shared")
	lib, err := d.db.GetLibrary(t.Context(), d.owner, d.lib)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("A", 52)
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	link := storage.PublicLink{ID: id, Owner: d.owner, Library: d.lib, Kind: "File", Path: "notes.txt",
		Snapshot: *lib.HeadCommitID, Remaining: 1, Expires: time.Now().Unix() - 1}
	if err := d.db.CreateLink(t.Context(), link, lib.HeadVersion); err != nil {
		t.Fatal(err)
	}
	page := d.req("GET", "/links", nil)
	address := regexp.MustCompile(`/s/[A-Z2-7]+`).FindString(page.Body.String())
	if address == "" || address == "/s/"+key {
		t.Fatal("missing new address for legacy link")
	}
	addresses := []string{"/s/" + key, address}
	for _, path := range addresses {
		if d.req("GET", path, nil).Code != 404 {
			t.Fatal("expired link allowed access")
		}
	}
	form := url.Values{"expires": {strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)}}
	if d.req("POST", "/links/"+id+"/expiry", form).Code != 303 {
		t.Fatal("renewal failed")
	}
	for _, path := range addresses {
		if w := d.req("POST", path, url.Values{}); w.Code != 200 || w.Body.String() != "shared" {
			t.Fatal("link not renewed")
		}
	}
	if d.req("POST", "/links/"+id+"/revoke", url.Values{}).Code != 303 || d.req("POST", "/links/"+id+"/expiry", form).Code != 404 {
		t.Fatal("revoked link could be renewed")
	}
	for _, path := range addresses {
		if d.req("GET", path, nil).Code != 404 {
			t.Fatal("revocation did not cover both addresses")
		}
	}
}

func TestWorkspaceLinksDoNotFollowRecreatedPaths(t *testing.T) {
	d := newDrive(t)
	d.call(201, "MKCOL", "inbox/", "")
	d.call(201, "PUT", "inbox/a", "v1")
	file := issuePublicLink(t, d, "inbox/a", "", false)
	collect := issuePublicLink(t, d, "inbox", "", true)
	// A second creation request can still be deriving its password when the
	// first link is revoked by a rename. Its original path check is now stale.
	pending := storage.PublicLink{ID: strings.Repeat("a", 64), Owner: d.owner, Library: d.lib,
		Path: "inbox", Kind: "Collect", Remaining: 100, Expires: time.Now().Add(time.Hour).Unix()}
	_, version, err := d.config.Catalog.LinkTarget(t.Context(), pending)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := d.db.GetLibrary(t.Context(), d.owner, d.lib)
	if err != nil {
		t.Fatal(err)
	}
	w := d.libraryAPI("POST", "/"+d.lib+"/file-actions", fmt.Sprintf(`{"Action":"rename","CommitId":%q,"Directory":".","Name":"moved","Names":["inbox"]}`, *lib.HeadCommitID))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	d.call(201, "MKCOL", "inbox/", "")
	d.call(201, "PUT", "inbox/a", "v2")
	if err := d.db.CreateLink(t.Context(), pending, version); !errors.Is(err, storage.ErrHeadConflict) {
		t.Fatalf("issued a stale collection link: %v", err)
	}
	for _, link := range []string{file, collect} {
		if w := d.req("GET", link, nil); w.Code != 404 {
			t.Fatal("link survived path reuse")
		}
	}
}

func TestWorkspaceCollectionOnlyAddsFiles(t *testing.T) {
	d := newDrive(t)
	d.call(201, "PUT", "report.txt", "owner copy")
	link := issuePublicLink(t, d, ".", "pass123", true)
	d.cookie = nil
	submit := func(secret string) int {
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		if err := form.WriteField("password", secret); err != nil {
			t.Fatal(err)
		}
		part, err := form.CreateFormFile("file", "report.txt")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(part, "visitor copy")
		form.Close()
		r := httptest.NewRequest("POST", origin+link, &buf)
		r.Header.Set("Content-Type", form.FormDataContentType())
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		d.web.ServeHTTP(w, r)
		return w.Code
	}
	if w := d.req("GET", link, nil); w.Code != 200 || strings.Contains(w.Body.String(), "report.txt") {
		t.Fatal("collection exposed contents")
	}
	if code := submit("secret0"); code != 403 {
		t.Fatalf("wrong password: %d", code)
	}
	if code := submit("pass123"); code != 200 {
		t.Fatalf("upload: %d", code)
	}
	if got := d.call(200, "GET", "report.txt", "").Body.String(); got != "owner copy" {
		t.Fatal("overwrote original")
	}
	if got := d.call(200, "GET", "report%20(1).txt", "").Body.String(); got != "visitor copy" {
		t.Fatal("missing visitor copy")
	}
	links, err := d.db.UserLinks(t.Context(), d.owner)
	if err != nil || len(links) != 1 || links[0].Remaining != 99 {
		t.Fatal("quota not charged exactly once")
	}
	ctx := t.Context()
	grant, err := d.db.LookupLink(ctx, links[0].ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.db.RevokeLink(ctx, d.owner, grant.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.config.Catalog.CollectFile(ctx, grant, "late.txt", strings.NewReader("late")); !errors.Is(err, storage.ErrLibraryNotFound) {
		t.Fatalf("expected publication to reject the revoked grant: %v", err)
	}
	d.call(404, "GET", "late.txt", "")
}

func TestWorkspaceLibraryRecoveryAndMarks(t *testing.T) {
	d := newDrive(t)
	d.call(201, "PUT", "note.txt", "live")
	link := issuePublicLink(t, d, "note.txt", "", false)
	ctx := t.Context()
	lib, err := d.db.GetLibrary(ctx, d.owner, d.lib)
	if err != nil {
		t.Fatal(err)
	}
	manage := "/libraries/" + d.lib + "/manage"
	marks := "/" + d.lib + "/marks"
	if w := d.req("POST", manage, url.Values{"action": {"rename"}, "name": {"Notes"}, "original": {"Office"}}); w.Code != 303 {
		t.Fatal("rename", w.Code)
	}
	for _, body := range []string{`{"Path":"note.txt","Favorite":true}`, `{"Path":"note.txt"}`} {
		if w := d.libraryAPI("POST", marks, body); w.Code != 200 {
			t.Fatal("mark", w.Code)
		}
	}
	for _, target := range []string{"/recent", "/favorites"} {
		if w := d.req("GET", target, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "note.txt") {
			t.Fatal("missing mark", target, w.Code)
		}
	}
	if err := d.db.TrashLibrary(ctx, d.owner, d.lib, "Notes", lib.HeadVersion-1, d.now); !errors.Is(err, storage.ErrHeadConflict) {
		t.Fatal("accepted stale confirmation")
	}
	if w := d.req("POST", manage, url.Values{"action": {"delete"}, "version": {strconv.FormatInt(lib.HeadVersion, 10)}, "confirm": {"Notes"}}); w.Code != 303 {
		t.Fatal("trash", w.Code)
	}
	if _, err := d.db.CreateDAVCredential(ctx, d.owner, d.lib, "late", "Laptop", d.now); !errors.Is(err, storage.ErrLibraryNotFound) {
		t.Fatalf("created a credential after library deletion: %v", err)
	}
	if w := d.libraryAPI("GET", "/"+d.lib, ""); w.Code != 404 {
		t.Fatal("deleted head visible", w.Code)
	}
	if w := d.libraryAPI("GET", "/"+d.lib+"/files?CommitId="+*lib.HeadCommitID, ""); w.Code != 404 {
		t.Fatal("deleted snapshot response", w.Code)
	}
	if w := d.req("GET", "/deleted-libraries", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Notes") {
		t.Fatal("missing deleted library", w.Code)
	}
	if err := d.db.RestoreLibrary(ctx, d.owner, d.lib, d.now.Add(31*24*time.Hour)); !errors.Is(err, storage.ErrLibraryNotFound) {
		t.Fatal("restored expired library")
	}
	if w := d.req("POST", "/deleted-libraries/"+d.lib+"/restore", url.Values{}); w.Code != 303 {
		t.Fatal("restore", w.Code)
	}
	current, err := d.db.GetLibrary(ctx, d.owner, d.lib)
	if err != nil || current.Name != "Notes" || *current.HeadCommitID != *lib.HeadCommitID {
		t.Fatal("head changed after recovery", err)
	}
	if w := d.req("GET", link, nil); w.Code != 404 {
		t.Fatal("revived old link")
	}
	d.call(401, "GET", "note.txt", "")
}

func TestWorkspaceSessionRevocation(t *testing.T) {
	f := newFixture(t)
	f.login()
	first := f.cookie
	f.login()
	current := f.cookie
	list := f.req("GET", "/user-settings/devices", nil)
	ids := regexp.MustCompile(`name="session" value="([0-9]+)"`).FindAllStringSubmatch(list.Body.String(), -1)
	if list.Code != 200 || len(ids) != 1 {
		t.Fatalf("other devices = %d, status %d", len(ids), list.Code)
	}
	for _, id := range []string{ids[0][1], "others"} {
		if w := f.req("POST", "/user-settings/devices", url.Values{"session": {id}}); w.Code != 303 {
			t.Fatal("revoke", w.Code)
		}
		f.cookie = first
		if w := f.req("GET", "/libraries", nil); w.Code != 303 {
			t.Fatal("revoked session still active")
		}
		f.login()
		first = f.cookie
		f.cookie = current
		if w := f.req("GET", "/libraries", nil); w.Code != 200 {
			t.Fatal("lost current session")
		}
	}
}
