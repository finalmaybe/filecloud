package webconsole_test

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/auth"
)

func TestUserSettingsRenameLoginUsername(t *testing.T) {
	f := newFixture(t)
	f.acceptLanguage = "en"
	const route = "/user-settings/username"
	if w := f.req("POST", route, url.Values{"username": {"stranger"}}); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated rename = %d, want 401", w.Code)
	}
	f.login()
	before, err := f.db.FindUserByUsername(t.Context(), "observer")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.sessions.SetAccountPassword(t.Context(), "Réserve", f.pass, "test", true); err != nil {
		t.Fatal(err)
	}
	other, err := f.db.FindUserByUsername(t.Context(), "Réserve")
	if err != nil {
		t.Fatal(err)
	}
	id, err := auth.NewUserID(nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := f.libraryAPI("PUT", "/"+id, `{"Name":"Keep this library"}`); w.Code != http.StatusCreated {
		t.Fatalf("create library = %d", w.Code)
	}
	if w := f.req("POST", "/user-settings", url.Values{"language": {"en"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("set language = %d", w.Code)
	}
	if w := f.req("POST", route, nil); w.Code != http.StatusForbidden {
		t.Fatalf("rename without Origin = %d, want 403", w.Code)
	}
	for _, tc := range []struct {
		name, message string
		status        int
	}{
		{"", "Your login username must be 1–128 characters long.", http.StatusBadRequest},
		{strings.Repeat("界", 129), "Your login username must be 1–128 characters long.", http.StatusBadRequest},
		{"\xff", "Your login username must be 1–128 characters long.", http.StatusBadRequest},
		{"RE\u0301SERVE", "This username is already taken.", http.StatusConflict},
	} {
		w := f.req("POST", route, url.Values{"username": {tc.name}})
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.message) || !strings.Contains(w.Body.String(), `value="observer"`) {
			t.Errorf("rename %q = %d; want %d, translated error, and unchanged username", tc.name, w.Code, tc.status)
		}
	}
	w := f.req("POST", route, url.Values{"username": {"A\u030Alva"}, "user_id": {other.ID}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/user-settings?saved=username" || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("rename response = %d, location %q", w.Code, w.Header().Get("Location"))
	}
	f.acceptLanguage = "zh-CN"
	settings := f.req("GET", w.Header().Get("Location"), nil)
	if settings.Code != http.StatusOK || settings.Header().Get("Content-Language") != "en" ||
		!strings.Contains(settings.Body.String(), `value="Ålva"`) || !strings.Contains(settings.Body.String(), "Your login username has been changed.") {
		t.Fatal("existing session did not show the new name and saved language")
	}
	if w := f.libraryAPI("GET", "/"+id, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Keep this library") {
		t.Fatal("existing session lost the owner's library")
	}
	after, err := f.db.FindUserByUsername(t.Context(), "ålva")
	if err != nil || after.ID != before.ID || after.PasswordHash != before.PasswordHash || after.Username != "Ålva" {
		t.Fatalf("rename did not preserve account ID and password or normalize the new name: %v", err)
	}
	if got, err := f.db.FindUserByUsername(t.Context(), other.Username); err != nil || got != other {
		t.Fatalf("rename affected another account: %v", err)
	}
	f.cookie = nil
	if w := f.req("POST", "/login", url.Values{"username": {"observer"}, "password": {f.pass}}); w.Code != http.StatusUnauthorized {
		t.Fatalf("old login name still works: %d", w.Code)
	}
	if w := f.req("POST", "/login", url.Values{"username": {"ÅLVA"}, "password": {f.pass}}); w.Code != http.StatusSeeOther {
		t.Fatalf("new login name failed: %d", w.Code)
	}
}

func TestUserSettingsProtectsConfiguredAdminUsername(t *testing.T) {
	f := newFixture(t)
	f.config.AdminUsers = []string{"OBSERVER"}
	f.mount()
	f.login()
	for _, tc := range []struct{ language, help string }{
		{"zh-CN", "按用户名授权，不能在网页中修改登录用户名"},
		{"en", "administrator access by username via --web-admin-user"},
	} {
		f.acceptLanguage = tc.language
		settings := f.req("GET", "/user-settings", nil)
		if settings.Code != http.StatusOK || !strings.Contains(settings.Body.String(), tc.help) || !strings.Contains(settings.Body.String(), "--web-admin-user") ||
			strings.Contains(settings.Body.String(), `action="/user-settings/username"`) || !strings.Contains(settings.Body.String(), "<bdi>observer</bdi>") {
			t.Fatalf("administrator settings did not show the locked username in %s", tc.language)
		}
		w := f.req("POST", "/user-settings/username", url.Values{"username": {"replacement"}})
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), tc.help) {
			t.Fatalf("administrator rename in %s = %d, want 403 with explanation", tc.language, w.Code)
		}
	}
	f.mount() // The configured name must still resolve after restart.
	if w := f.req("GET", "/accounts", nil); w.Code != http.StatusOK {
		t.Fatalf("configured name lost administrator authorization: %d", w.Code)
	}
	f.config.AdminUsers = nil
	f.mount()
	if w := f.req("POST", "/user-settings/username", url.Values{"username": {"replacement"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("former administrator remains blocked: %d", w.Code)
	}
}

const avatarRoute = "/user-settings/avatar"

func TestUserSettingsAvatarIsPrivate(t *testing.T) {
	f := newFixture(t)
	if w := f.req("GET", avatarRoute, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous avatar read = %d, location %q", w.Code, w.Header().Get("Location"))
	}
	red := testAvatar(t, "png", 12, 9, color.NRGBA{R: 255, A: 255})
	// The upload exceeds the ordinary form limit and includes trailing non-image data.
	red = append(red, bytes.Repeat([]byte("<svg>untrusted</svg>"), 1024)...)
	post := avatarRequest(t, red, nil)
	if w := serveSettingsRequest(f, post); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous upload = %d", w.Code)
	}
	f.login()
	firstCookie := f.cookie
	if w := f.req("GET", "/libraries", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `href="#i-avatar"`) || strings.Contains(w.Body.String(), `src="`+avatarRoute+`"`) {
		t.Fatal("menu did not render its default avatar")
	}
	for _, inputOrigin := range []string{"", "https://other.example"} {
		post := avatarRequest(t, red, nil)
		post.Header.Set("Origin", inputOrigin)
		if w := serveSettingsRequest(f, post); w.Code != http.StatusForbidden {
			t.Fatalf("upload with Origin %q = %d, want 403", inputOrigin, w.Code)
		}
	}
	if w := f.req("GET", avatarRoute, nil); w.Code != http.StatusNotFound {
		t.Fatalf("unconfigured avatar = %d, want 404", w.Code)
	}
	w := serveSettingsRequest(f, avatarRequest(t, red, nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/user-settings?saved=avatar" {
		t.Fatalf("upload PNG = %d, Location %q", w.Code, w.Header().Get("Location"))
	}
	f.acceptLanguage = "en"
	settings := f.req("GET", w.Header().Get("Location"), nil)
	if settings.Code != http.StatusOK || !strings.Contains(settings.Body.String(), "Your avatar has been updated.") ||
		strings.Count(settings.Body.String(), `src="`+avatarRoute+`"`) != 2 {
		t.Fatal("updated avatar did not appear in the menu and settings preview")
	}
	first := f.req("GET", avatarRoute, nil)
	checkAvatar(t, first, 12, 9)
	if bytes.Contains(first.Body.Bytes(), []byte("untrusted")) {
		t.Fatal("avatar serves bytes outside the decoded image")
	}
	head := f.req("HEAD", avatarRoute, nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(first.Body.Len()) {
		t.Fatalf("avatar HEAD = %d, length %q, body length %d", head.Code, head.Header().Get("Content-Length"), head.Body.Len())
	}

	if err := f.sessions.SetAccountPassword(t.Context(), "second", f.pass, "test", true); err != nil {
		t.Fatal(err)
	}
	login := f.req("POST", "/login", url.Values{"username": {"second"}, "password": {f.pass}})
	if login.Code != http.StatusSeeOther {
		t.Fatalf("second login = %d", login.Code)
	}
	f.cookie = login.Result().Cookies()[0]
	owner, err := f.db.FindUserByUsername(t.Context(), "observer")
	if err != nil {
		t.Fatal(err)
	}
	claimedOwner := avatarRoute + "?user_id=" + url.QueryEscape(owner.ID)
	if w := f.req("GET", claimedOwner, nil); w.Code != http.StatusNotFound {
		t.Fatalf("second account obtained another avatar: %d", w.Code)
	}
	blue := testAvatar(t, "jpeg", 7, 5, color.NRGBA{B: 255, A: 255})
	post = avatarRequest(t, blue, nil)
	post.URL.RawQuery = "user_id=" + url.QueryEscape(owner.ID)
	if w := serveSettingsRequest(f, post); w.Code != http.StatusSeeOther {
		t.Fatalf("upload JPEG = %d", w.Code)
	}
	checkAvatar(t, f.req("GET", claimedOwner, nil), 7, 5)
	f.cookie = firstCookie
	if w := f.req("GET", avatarRoute, nil); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), first.Body.Bytes()) {
		t.Fatal("second account's upload changed the first account's avatar")
	}
}

func TestUserSettingsAvatarUploadValidatesFileAndRequest(t *testing.T) {
	f := newFixture(t)
	f.login()
	valid := testAvatar(t, "png", 10, 10, color.NRGBA{A: 255})
	if w := serveSettingsRequest(f, avatarRequest(t, valid, nil)); w.Code != http.StatusSeeOther {
		t.Fatalf("initial upload = %d", w.Code)
	}
	before := f.req("GET", avatarRoute, nil)
	for _, tc := range []struct {
		name     string
		data     []byte
		epilogue []byte
		status   int
	}{
		{"non-image", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), nil, http.StatusBadRequest},
		{"truncated PNG", valid[:33], nil, http.StatusBadRequest},
		{"too wide", testAvatar(t, "png", 1025, 1, color.NRGBA{}), nil, http.StatusBadRequest},
		{"too tall", testAvatar(t, "jpeg", 1, 1025, color.NRGBA{}), nil, http.StatusBadRequest},
		{"file limit", append(bytes.Clone(valid), make([]byte, (2<<20)+1-len(valid))...), nil, http.StatusRequestEntityTooLarge},
		{"chunked request limit", valid, make([]byte, (2<<20)+(16<<10)), http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := avatarRequest(t, tc.data, tc.epilogue)
			if tc.epilogue != nil {
				r.ContentLength = -1
			}
			if w := serveSettingsRequest(f, r); w.Code != tc.status {
				t.Fatalf("avatar upload = %d, want %d", w.Code, tc.status)
			}
			if w := f.req("GET", avatarRoute, nil); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), before.Body.Bytes()) {
				t.Fatal("invalid upload changed the saved avatar")
			}
		})
	}
	if w := f.req("POST", avatarRoute, url.Values{"avatar": {"not multipart"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("non-multipart upload = %d", w.Code)
	}
	for _, route := range []string{"/user-settings", "/user-settings/username", "/logout", "/login"} {
		w := f.req("POST", route, url.Values{"padding": {strings.Repeat("x", 16<<10)}})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "无效表单") {
			t.Errorf("%s no longer has the ordinary 16 KiB form limit: %d", route, w.Code)
		}
	}
	if w := serveSettingsRequest(f, avatarRequest(t, testAvatar(t, "png", 1024, 1024, color.NRGBA{A: 255}), nil)); w.Code != http.StatusSeeOther {
		t.Fatalf("replace avatar at the size boundary = %d", w.Code)
	}
	checkAvatar(t, f.req("GET", avatarRoute, nil), 1024, 1024)
}

func testAvatar(t *testing.T, format string, width, height int, fill color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetNRGBA(x, y, fill)
		}
	}
	var b bytes.Buffer
	var err error
	if format == "jpeg" {
		err = jpeg.Encode(&b, img, nil)
	} else {
		err = png.Encode(&b, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func avatarRequest(t *testing.T, file, epilogue []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	multipartBody := multipart.NewWriter(&body)
	part, err := multipartBody.CreateFormFile("avatar", "avatar.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(file); err != nil {
		t.Fatal(err)
	}
	if err := multipartBody.Close(); err != nil {
		t.Fatal(err)
	}
	body.Write(epilogue)
	r := httptest.NewRequest("POST", origin+avatarRoute, &body)
	r.Header.Set("Content-Type", multipartBody.FormDataContentType())
	r.Header.Set("Origin", origin)
	return r
}

func serveSettingsRequest(f *fixture, r *http.Request) *httptest.ResponseRecorder {
	r.Header.Set("Accept-Language", f.acceptLanguage)
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	w := httptest.NewRecorder()
	f.web.ServeHTTP(w, r)
	return w
}

func checkAvatar(t *testing.T, w *httptest.ResponseRecorder, width, height int) {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("avatar response = %d, headers %v", w.Code, w.Header())
	}
	img, err := png.Decode(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode served avatar: %v", err)
	}
	if got := img.Bounds().Size(); got != image.Pt(width, height) {
		t.Fatalf("served avatar dimensions = %v; want %dx%d", got, width, height)
	}
}
