package webconsole_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
)

const (
	testPendingCookie = "filecloud_pending_login"
	testLoginTOTPPath = "/login/totp"
)

func responseCookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

func webLoginAttempt(t *testing.T, f *fixture, name, password, code string) *httptest.ResponseRecorder {
	t.Helper()
	w := f.req(http.MethodPost, "/login", url.Values{"username": {name}, "password": {password}})
	if w.Header().Get("Location") != testLoginTOTPPath {
		return w
	}
	previous := f.cookie
	defer func() { f.cookie = previous }()
	f.cookie = responseCookie(w, testPendingCookie)
	if f.cookie == nil || responseCookie(w, auth.BrowserCookieName) != nil {
		t.Fatal("password step did not issue only a pending credential")
	}
	return f.req(http.MethodPost, testLoginTOTPPath, url.Values{"totp_code": {code}})
}

func TestWebLoginSeparateTOTPForm(t *testing.T) {
	f := newFixture(t)
	const login = "/login"
	f.acceptLanguage = "en"
	passwordForm := url.Values{"username": {"observer"}, "password": {f.pass}}
	if w := f.req(http.MethodGet, login, nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `name="totp_code"`) || !strings.Contains(w.Body.String(), `name="password"`) {
		t.Fatal("sign-in did not start with a password-only form")
	}
	if w := f.req(http.MethodPost, login, passwordForm); w.Header().Get("Location") != "/libraries" || responseCookie(w, auth.BrowserCookieName) == nil || responseCookie(w, testPendingCookie) != nil {
		t.Fatal("account without MFA did not sign in directly")
	}
	user, err := f.config.Store.FindUserByUsername(t.Context(), "observer")
	if err != nil {
		t.Fatal(err)
	}
	key := enableRecoveryTOTP(t, f, user.ID, f.pass)
	f.now = f.now.Add(time.Minute)
	codeForm := url.Values{"totp_code": {authenticatorCode(key, f.now)}}

	wrong := func(username string) *httptest.ResponseRecorder {
		return f.req(http.MethodPost, login, url.Values{"username": {username}, "password": {"wrong"}})
	}
	wrongPassword, unknownUser := wrong("observer"), wrong("not-a-user")
	if wrongPassword.Code != http.StatusUnauthorized || wrongPassword.Code != unknownUser.Code || wrongPassword.Body.String() != unknownUser.Body.String() ||
		wrongPassword.Header().Get("Set-Cookie") != "" || strings.Contains(wrongPassword.Body.String(), `name="totp_code"`) {
		t.Fatal("wrong password or unknown user did not fail uniformly on the first form")
	}
	assertRestart := func(method string, form url.Values) {
		t.Helper()
		w := f.req(method, testLoginTOTPPath, form)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?done=login-expired" || responseCookie(w, auth.BrowserCookieName) != nil {
			t.Fatal("unusable pending credential did not return to password login")
		}
	}
	assertRestart(http.MethodGet, nil)
	assertRestart(http.MethodPost, codeForm)
	f.cookie = &http.Cookie{Name: testPendingCookie, Value: "login_" + strings.Repeat("A", 43)}
	assertRestart(http.MethodPost, codeForm)
	f.cookie = nil

	start := func() *http.Cookie {
		t.Helper()
		w := f.req(http.MethodPost, login, passwordForm)
		cookie := responseCookie(w, testPendingCookie)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != testLoginTOTPPath || responseCookie(w, auth.BrowserCookieName) != nil ||
			cookie == nil || cookie.Value == "" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != login || cookie.MaxAge != 300 ||
			strings.Contains(w.Body.String(), f.pass) || strings.Contains(w.Body.String(), cookie.Value) {
			t.Fatal("password step did not issue an isolated, short-lived pending cookie")
		}
		return cookie
	}
	pending := start()
	f.cookie = &http.Cookie{Name: auth.BrowserCookieName, Value: pending.Value}
	if w := f.req(http.MethodGet, "/libraries", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != login {
		t.Fatal("pending credential authenticated a protected page")
	}
	f.cookie = pending
	w := f.req(http.MethodGet, testLoginTOTPPath, nil)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "Two-step verification") ||
		!strings.Contains(w.Body.String(), `autocomplete="one-time-code"`) || !strings.Contains(w.Body.String(), "Back to sign-in") ||
		strings.Contains(w.Body.String(), `name="password"`) || strings.Contains(w.Body.String(), `name="username"`) ||
		strings.Contains(w.Body.String(), f.pass) || strings.Contains(w.Body.String(), pending.Value) {
		t.Fatal("second step did not render a separate uncached code form")
	}
	if w := f.req(http.MethodPost, testLoginTOTPPath, nil); w.Code != http.StatusForbidden {
		t.Fatal("second step accepted a POST without the same-origin check")
	}
	for _, code := range []string{"", "invalid"} {
		w = f.req(http.MethodPost, testLoginTOTPPath, url.Values{"totp_code": {code}})
		if w.Code != http.StatusUnauthorized || responseCookie(w, auth.BrowserCookieName) != nil || !strings.Contains(w.Body.String(), "Enter a fresh 6-digit code") || strings.Contains(w.Body.String(), `name="password"`) {
			t.Fatal("bad code did not allow a retry without issuing a session")
		}
	}
	w = f.req(http.MethodPost, testLoginTOTPPath, url.Values{"cancel": {"yes"}})
	if cookie := responseCookie(w, testPendingCookie); w.Code != http.StatusSeeOther || w.Header().Get("Location") != login || cookie == nil || cookie.MaxAge != -1 {
		t.Fatal("back action did not clear the pending credential")
	}
	assertRestart(http.MethodPost, codeForm) // The cancelled cookie is unusable server-side as well.

	f.cookie = nil
	f.cookie = start()
	f.now = f.now.Add(auth.PendingLoginLifetime)
	assertRestart(http.MethodPost, url.Values{"totp_code": {authenticatorCode(key, f.now)}})
	assertRestart(http.MethodGet, nil)

	f.cookie = nil
	f.cookie = start()
	codeForm.Set("totp_code", authenticatorCode(key, f.now))
	w = f.req(http.MethodPost, testLoginTOTPPath, codeForm)
	session := responseCookie(w, auth.BrowserCookieName)
	if gone := responseCookie(w, testPendingCookie); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/libraries" || session == nil || session.Value == "" || gone == nil || gone.MaxAge != -1 {
		t.Fatal("valid code did not exchange the pending cookie for a session")
	}
	assertRestart(http.MethodPost, codeForm)
	f.cookie = session
	if f.req(http.MethodGet, "/libraries", nil).Code != http.StatusOK {
		t.Fatal("verified session was not accepted")
	}
}
