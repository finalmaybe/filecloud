package webconsole_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/auth"
)

func TestBrowserLanguageNegotiation(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct{ header, lang string }{
		{"en-GB,en;q=0.8", "en"},
		{"de,zh-Hant-TW;q=0.9,en;q=0.8", "zh-CN"},
		{"zh;q=0.4,en-US;q=0.9", "en"},
		{"de,en;q=0", "zh-CN"},
		{"fr", "zh-CN"}, {"", "zh-CN"},
	} {
		f.acceptLanguage = tc.header
		w := f.req("GET", "/login", nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Language") != tc.lang || !strings.Contains(w.Body.String(), `<html lang="`+tc.lang+`">`) {
			t.Errorf("Accept-Language %q: status %d, page language %q; want %q", tc.header, w.Code, w.Header().Get("Content-Language"), tc.lang)
		}
	}
	f.acceptLanguage = "en-US"
	w := f.req("POST", "/login", url.Values{"username": {"observer"}, "password": {"wrong"}})
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "Incorrect username or password.") {
		t.Error("login error did not use the browser language")
	}
}

func TestAccountLanguageOverridesBrowser(t *testing.T) {
	f := newFixture(t)
	f.acceptLanguage = "zh-CN"
	set := func(language string, status int) {
		t.Helper()
		if got := f.req("POST", "/user-settings", url.Values{"language": {language}}).Code; got != status {
			t.Fatalf("set language %q: status %d, want %d", language, got, status)
		}
	}
	set("en", http.StatusUnauthorized)
	f.login()
	if page := f.req("GET", "/libraries", nil); !strings.Contains(page.Body.String(), `href="/user-settings"`) {
		t.Fatal("regular user has no settings link")
	}
	set("en", http.StatusSeeOther)
	set("fr", http.StatusBadRequest)
	if err := f.sessions.SetAccountPassword(t.Context(), "second", f.pass, "test", true); err != nil {
		t.Fatal(err)
	}
	second := f.req("POST", "/login", url.Values{"username": {"second"}, "password": {f.pass}})
	if second.Code != http.StatusSeeOther {
		t.Fatal("second account could not sign in")
	}
	f.cookie = second.Result().Cookies()[0]
	if got := f.req("GET", "/libraries", nil).Header().Get("Content-Language"); got != "zh-CN" {
		t.Fatalf("second account inherited the first account’s language: %q", got)
	}
	f.login() // A new session on a Chinese browser still uses the account preference.
	settings := f.req("GET", "/user-settings?saved=1", nil)
	if settings.Code != http.StatusOK || settings.Header().Get("Content-Language") != "en" || !strings.Contains(settings.Body.String(), "<title>User settings · Filecloud</title>") || !strings.Contains(settings.Body.String(), "Your language preference has been saved.") {
		t.Fatal("saved preference did not apply to settings in the new session")
	}
	id, _ := auth.NewUserID(nil)
	if f.libraryAPI("PUT", "/"+id, `{"Name":"用户设置"}`).Code != http.StatusCreated {
		t.Fatal("create library")
	}
	library := f.req("GET", "/libraries/"+id, nil)
	if library.Code != http.StatusOK || !strings.Contains(library.Body.String(), `<title>用户设置 · Filecloud</title>`) || strings.Contains(library.Body.String(), "还没有同步过文件") {
		t.Fatal("library UI must be translated without translating the library name")
	}
	f.acceptLanguage = "en-AU"
	set("zh", http.StatusSeeOther)
	if got := f.req("GET", "/no-such-page", nil).Header().Get("Content-Language"); got != "zh-CN" {
		t.Fatalf("signed-in error page language = %q, want zh-CN", got)
	}
	set("auto", http.StatusSeeOther)
	for header, want := range map[string]string{"en-AU": "en", "zh-TW": "zh-CN"} {
		f.acceptLanguage = header
		if got := f.req("GET", "/user-settings", nil).Header().Get("Content-Language"); got != want {
			t.Errorf("restored automatic preference, browser %q: got %q, want %q", header, got, want)
		}
	}
}
