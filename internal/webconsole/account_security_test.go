package webconsole_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
)

func TestAccountSecurityTOTPAcrossWebAPIAndWebDAV(t *testing.T) {
	d := newDrive(t)
	d.acceptLanguage = "en"
	oldCookie := d.cookie
	const security = "/user-settings/security"
	password := url.Values{"current_password": {d.pass}}
	set := func(action, pw, code string) *httptest.ResponseRecorder {
		return d.req(http.MethodPost, security+"/totp/"+action, url.Values{"current_password": {pw}, "totp_code": {code}})
	}
	login := func(pw, code string) *httptest.ResponseRecorder {
		return d.req(http.MethodPost, "/login", url.Values{"username": {"observer"}, "password": {pw}, "totp_code": {code}})
	}
	apiLogin := func(pw, code string) *httptest.ResponseRecorder {
		data := map[string]string{"Username": "observer", "Password": pw, "DeviceName": "cli"}
		if code != "" {
			data["TOTPCode"] = code
		}
		body, err := json.Marshal(data)
		if err != nil {
			t.Fatal("could not encode API sign-in")
		}
		r := httptest.NewRequest(http.MethodPost, "/v1/sessions", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		d.sessions.ServeHTTP(w, r)
		return w
	}
	apiToken := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		var reply struct{ Session auth.Session }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Session.AccessToken == "" {
			t.Fatal("API sign-in did not issue a token")
		}
		return reply.Session.AccessToken
	}
	checkAPIFailure := func(w *httptest.ResponseRecorder, code int) {
		t.Helper()
		var reply struct {
			RetCode int
			Session *auth.Session
		}
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != "Bearer" ||
			json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.RetCode != code || reply.Session != nil {
			t.Fatal("API failure returned the wrong status or issued a session")
		}
	}
	const mark = `<code id="totp-setup-key">`
	if settings := d.req(http.MethodGet, "/user-settings", nil); settings.Code != http.StatusOK ||
		!strings.Contains(settings.Body.String(), `href="/user-settings/security"`) || strings.Contains(settings.Body.String(), `name="new_password"`) {
		t.Fatal("user settings did not link to a separate account security page")
	}
	if w := d.req(http.MethodGet, security, nil); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `href="/user-settings/security" aria-current="page"`) ||
		!strings.Contains(w.Body.String(), "Account security") || !strings.Contains(w.Body.String(), "Two-step verification is off") {
		t.Fatal("account security did not show the active navigation and localized disabled state")
	}
	if w := d.req(http.MethodPost, security+"/totp/setup", nil); w.Code != http.StatusForbidden {
		t.Fatal("TOTP setup accepted missing Origin")
	}
	if w := set("setup", "wrong-password", ""); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), mark) {
		t.Fatal("TOTP setup exposed a key without the current password")
	}
	w := d.req(http.MethodPost, security+"/totp/setup", password)
	_, suffix, found := strings.Cut(w.Body.String(), mark)
	key, _, _ := strings.Cut(suffix, "</code>")
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(key)
	if w.Code != http.StatusOK || !found || err != nil || len(seed) != 20 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Location") != "" {
		t.Fatal("setup did not display an uncached manual key in the same response")
	}
	if w := d.req(http.MethodGet, security, nil); strings.Contains(w.Body.String(), key) {
		t.Fatal("the pending key was displayed again on GET")
	}
	code := authenticatorCode(seed, d.now)
	if set("enable", "wrong-password", code).Code != http.StatusBadRequest || set("enable", d.pass, "abcdef").Code != http.StatusBadRequest {
		t.Fatal("enable did not require the correct current password and code")
	}
	oldAPI := apiToken(apiLogin(d.pass, "")) // Pending setup does not change sign-in.
	w = set("enable", d.pass, code)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?done=totp-enabled" || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].MaxAge != -1 {
		t.Fatal("enable did not complete setup and expire the current browser session")
	}
	if d.req(http.MethodGet, security, nil).Code != http.StatusSeeOther {
		t.Fatal("old browser cookie survived enable")
	}
	apiSessionStatus := func(token string) int {
		r := httptest.NewRequest(http.MethodGet, origin+"/v1/libraries", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		d.config.Catalog.ServeHTTP(w, r)
		return w.Code
	}
	if apiSessionStatus(oldAPI) != http.StatusUnauthorized {
		t.Fatal("old API token survived enable")
	}
	d.call(http.StatusCreated, "PUT", "mfa.txt", "WebDAV remains available")
	d.cookie = nil
	checkAPIFailure(apiLogin("wrong-password", code), 1001)
	checkAPIFailure(apiLogin(d.pass, ""), auth.SessionTOTPCode)
	checkAPIFailure(apiLogin(d.pass, code), auth.SessionTOTPCode) // Confirmation consumed the step.
	w = login(d.pass, "")
	if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 || !strings.Contains(w.Body.String(), "Enter a fresh 6-digit code") {
		t.Fatal("Web login without MFA code did not fail with localized feedback")
	}
	advance := func(last string) string {
		for {
			d.now = d.now.Add(30 * time.Second)
			if code := authenticatorCode(seed, d.now); code != last {
				return code
			}
		}
	}
	code = advance(code)
	w = login(d.pass, code)
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 1 {
		t.Fatal("fresh code did not issue a Web session")
	}
	d.cookie = w.Result().Cookies()[0]
	if w = d.req(http.MethodGet, security, nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), key) || strings.Contains(w.Body.String(), mark) ||
		!strings.Contains(w.Body.String(), "Two-step verification is on") || !strings.Contains(w.Body.String(), `action="`+security+`/totp/disable"`) {
		t.Fatal("enabled security page did not show state without disclosing the key")
	}
	if w = set("setup", d.pass, ""); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), mark) || strings.Contains(w.Body.String(), key) {
		t.Fatal("setup could be repeated or a key was displayed for an enabled account")
	}
	checkAPIFailure(apiLogin(d.pass, code), auth.SessionTOTPCode)
	code = advance(code)
	token := apiToken(apiLogin(d.pass, code))
	if apiSessionStatus(token) != http.StatusOK {
		t.Fatal("fresh code did not issue an active API session")
	}
	if set("disable", d.pass, code).Code != http.StatusBadRequest {
		t.Fatal("API login code was replayable to disable TOTP")
	}
	// Move past the shared five-attempt window before one more successful verification.
	d.now = d.now.Add(5 * time.Minute)
	code = advance(code)
	if set("disable", "wrong-password", code).Code != http.StatusBadRequest {
		t.Fatal("disable accepted a code without the current password")
	}
	w = set("disable", d.pass, code)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?done=totp-disabled" || apiSessionStatus(token) != http.StatusUnauthorized {
		t.Fatal("disable did not revoke API sessions")
	}
	for _, revoked := range []*http.Cookie{oldCookie, d.cookie} {
		d.cookie = revoked
		if d.req(http.MethodGet, security, nil).Code != http.StatusSeeOther {
			t.Fatal("a revoked browser session is still active")
		}
	}
	d.call(http.StatusOK, "GET", "mfa.txt", "")
	d.cookie = nil
	if login(d.pass, "").Code != http.StatusSeeOther {
		t.Fatal("Web login without TOTP remained blocked after disabling it")
	}
	apiToken(apiLogin(d.pass, ""))
}

func authenticatorCode(seed []byte, now time.Time) string {
	mac := hmac.New(sha1.New, seed)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(now.Unix()/30)))
	sum := mac.Sum(nil)
	offset := sum[19] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[offset:])&0x7fffffff)%1000000)
}
