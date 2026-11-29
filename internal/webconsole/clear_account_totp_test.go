package webconsole_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestClearAccountTOTPReauthenticatesAdministrator(t *testing.T) {
	d := newDrive(t)
	f := d.fixture
	operator, operatorPass := newRecoveryAccount(t, f, "operator")
	other, otherPass := newRecoveryAccount(t, f, "other")
	f.config.AdminUsers = []string{"operator", "observer"}
	f.mount()
	f.acceptLanguage = "en"
	path := "/accounts/" + d.owner + "/clear-totp"
	confirm := url.Values{"confirm": {"yes"}, "current_password": {operatorPass}}

	f.cookie = nil
	if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous clear: status %d", w.Code)
	}
	f.cookie = recoveryLogin(t, f, other.Username, otherPass, "")
	if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusForbidden {
		t.Fatalf("non-administrator clear: status %d", w.Code)
	}

	f.now = f.now.Truncate(30 * time.Second)
	targetKey := enableRecoveryTOTP(t, f, d.owner, d.pass)
	otherKey := enableRecoveryTOTP(t, f, other.ID, otherPass)
	actorKey := enableRecoveryTOTP(t, f, operator.ID, operatorPass)
	f.now = f.now.Add(90 * time.Second)
	targetCookie := recoveryLogin(t, f, "observer", d.pass, authenticatorCode(targetKey, f.now))
	f.now = f.now.Add(90 * time.Second)
	targetCode := authenticatorCode(targetKey, f.now)
	targetCLI := recoveryAPIToken(t, f, "observer", d.pass, targetCode, "CLI")
	f.now = f.now.Add(90 * time.Second)
	targetDesktop := recoveryAPIToken(t, f, "observer", d.pass, authenticatorCode(targetKey, f.now), "Desktop")
	loginCode := authenticatorCode(actorKey, f.now)
	operatorCookie := recoveryLogin(t, f, operator.Username, operatorPass, loginCode)
	f.cookie = operatorCookie

	list := f.req(http.MethodGet, "/accounts", nil)
	body := list.Body.String()
	if list.Code != http.StatusOK || !strings.Contains(body, `action="`+path+`"`) ||
		!strings.Contains(body, `commandfor="clear-totp-`+other.ID+`"`) || strings.Contains(body, `commandfor="clear-totp-`+operator.ID+`"`) ||
		!strings.Contains(body, "Verify the user’s identity out of band first") || !strings.Contains(body, "‘observer’") ||
		!strings.Contains(body, "Your administrator password") || !strings.Contains(body, "Fresh code from your own authenticator") ||
		!strings.Contains(body, `maxlength="6" required`) {
		t.Fatal("account list did not show localized recovery controls only for the other TOTP accounts")
	}
	for _, key := range [][]byte{targetKey, otherKey, actorKey} {
		if strings.Contains(body, base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key)) {
			t.Fatal("the account list exposed a setup key")
		}
	}
	f.acceptLanguage = "zh-CN"
	if w := f.req(http.MethodGet, "/accounts", nil); !strings.Contains(w.Body.String(), "请先线下核实用户身份") || !strings.Contains(w.Body.String(), "清除 TOTP") {
		t.Fatal("Chinese recovery controls are missing")
	}
	f.acceptLanguage = "en"

	for _, crossOrigin := range []string{"", "https://another.example"} {
		r := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(confirm.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if crossOrigin != "" {
			r.Header.Set("Origin", crossOrigin)
		}
		r.AddCookie(operatorCookie)
		w := httptest.NewRecorder()
		f.web.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("POST without matching Origin: status %d", w.Code)
		}
	}
	if w := f.req(http.MethodGet, path, nil); w.Code != http.StatusNotFound {
		t.Fatalf("GET unexpectedly matched the clear route: status %d", w.Code)
	}
	if w := f.req(http.MethodPost, "/accounts/"+operator.ID+"/clear-totp", confirm); w.Code != http.StatusForbidden {
		t.Fatalf("self clear: status %d", w.Code)
	}
	if w := f.req(http.MethodPost, path, url.Values{"current_password": {operatorPass}}); w.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed clear: status %d", w.Code)
	}
	for range 5 {
		if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Enter a fresh 6-digit code") {
			t.Fatal("missing code was not rejected")
		}
		if w := f.req(http.MethodPost, path, url.Values{"confirm": {"yes"}, "current_password": {d.pass}, "totp_code": {loginCode}}); w.Code != http.StatusBadRequest ||
			!strings.Contains(w.Body.String(), "The current password is incorrect") || strings.Contains(w.Body.String(), d.pass) {
			t.Fatal("recovery did not reject the target password before checking the code")
		}
	}
	confirm.Set("totp_code", loginCode)
	if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusBadRequest {
		t.Fatal("the administrator’s login code could be replayed for recovery")
	}
	confirm.Set("totp_code", "invalid")
	for range 3 { // The earlier login and replay also counted in the same window.
		if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusBadRequest {
			t.Fatalf("wrong code: status %d", w.Code)
		}
	}
	if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "300" {
		t.Fatal("online recovery did not share the authentication attempt budget")
	}
	if enabled, _, err := f.sessions.TOTPStatus(t.Context(), d.owner); err != nil || !enabled {
		t.Fatal("a rejected request changed target TOTP")
	}
	if w := webLoginAttempt(t, f, "observer", d.pass, ""); w.Code != http.StatusUnauthorized {
		t.Fatal("target signed in without TOTP before recovery")
	}

	f.now = f.now.Add(storage.TOTPAttemptWindow)
	fresh := authenticatorCode(actorKey, f.now)
	confirm.Set("totp_code", fresh)
	w := f.req(http.MethodPost, path, confirm)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/accounts?done=clear-totp" || len(w.Result().Cookies()) != 0 {
		t.Fatalf("confirmed recovery did not redirect without issuing or clearing a cookie: status %d", w.Code)
	}
	if w := f.req(http.MethodGet, w.Header().Get("Location"), nil); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "TOTP cleared.") || strings.Contains(w.Body.String(), `action="`+path+`"`) {
		t.Fatal("administrator’s session or recovery success feedback was lost")
	}
	if w := f.req(http.MethodPost, "/accounts/"+other.ID+"/clear-totp", confirm); w.Code != http.StatusBadRequest {
		t.Fatal("a recovery code could be replayed for another target")
	}
	if w := webLoginAttempt(t, f, operator.Username, operatorPass, fresh); w.Code != http.StatusUnauthorized {
		t.Fatal("a recovery code could be replayed for sign-in")
	}
	for _, token := range []string{targetCLI, targetDesktop} {
		r := httptest.NewRequest(http.MethodGet, origin+"/v1/libraries", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		f.config.Catalog.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatal("a target API session survived recovery")
		}
	}
	f.cookie = targetCookie
	if w := f.req(http.MethodGet, "/libraries", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatal("the target browser session survived recovery")
	}
	f.cookie = recoveryLogin(t, f, "observer", d.pass, "")
	if w := f.req(http.MethodGet, "/libraries/"+d.lib, nil); w.Code != http.StatusOK {
		t.Fatal("target library was inaccessible after signing in again")
	}
	d.call(http.StatusOK, "OPTIONS", "", "")
}

func TestClearAccountTOTPUsesStableIDAndDoesNotRevokeOnRetry(t *testing.T) {
	f := newFixture(t)
	f.config.AdminUsers = []string{"observer"}
	f.mount()
	f.login()
	actor := f.cookie
	lost, password := newRecoveryAccount(t, f, "lost")
	plain, _ := newRecoveryAccount(t, f, "plain")
	enableRecoveryTOTP(t, f, lost.ID, password)
	path := "/accounts/" + lost.ID + "/clear-totp"
	f.acceptLanguage = "en"
	body := f.req(http.MethodGet, "/accounts", nil).Body.String()
	if !strings.Contains(body, `action="`+path+`"`) || strings.Contains(body, `name="totp_code"`) || strings.Contains(body, `/accounts/`+plain.ID+`/clear-totp`) {
		t.Fatal("a password-only administrator did not get the expected recovery form")
	}
	if err := f.db.RenameUser(t.Context(), lost.ID, "renamed", f.now); err != nil {
		t.Fatal("rename target failed")
	}
	confirm := url.Values{"confirm": {"yes"}, "current_password": {f.pass}, "username": {plain.Username}}
	if w := f.req(http.MethodPost, "/accounts/missing/clear-totp", confirm); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Account not found.") {
		t.Fatal("missing target did not return not found")
	}
	if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusSeeOther {
		t.Fatalf("clear by ID with a stale form: status %d", w.Code)
	}
	newCookie := recoveryLogin(t, f, "renamed", password, "")
	f.cookie = actor
	if w := f.req(http.MethodPost, path, confirm); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "No sessions were revoked") {
		t.Fatal("retry on disabled TOTP did not report no change")
	}
	f.cookie = newCookie
	if w := f.req(http.MethodGet, "/libraries", nil); w.Code != http.StatusOK {
		t.Fatal("a repeated clear revoked the freshly signed-in target’s session")
	}
}

func newRecoveryAccount(t *testing.T, f *fixture, name string) (storage.User, string) {
	t.Helper()
	password := rand.Text()[:18]
	if err := f.sessions.SetAccountPassword(t.Context(), name, password, "test", true); err != nil {
		t.Fatal("could not create recovery test account")
	}
	user, err := f.db.FindUserByUsername(t.Context(), name)
	if err != nil {
		t.Fatal("could not find recovery test account")
	}
	return user, password
}

func enableRecoveryTOTP(t *testing.T, f *fixture, id, password string) []byte {
	t.Helper()
	key, err := f.sessions.PrepareTOTP(t.Context(), id, password, "test")
	if err != nil {
		t.Fatal("could not prepare TOTP")
	}
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(key)
	if err != nil || f.sessions.ChangeTOTP(t.Context(), id, password, authenticatorCode(seed, f.now), "test", true) != nil {
		t.Fatal("could not enable TOTP")
	}
	t.Cleanup(func() { clear(seed) })
	return seed
}

func recoveryLogin(t *testing.T, f *fixture, name, password, code string) *http.Cookie {
	t.Helper()
	w := webLoginAttempt(t, f, name, password, code)
	cookie := responseCookie(w, auth.BrowserCookieName)
	if w.Code != http.StatusSeeOther || cookie == nil || cookie.Value == "" {
		t.Fatalf("Web sign-in did not issue a cookie: status %d", w.Code)
	}
	return cookie
}

func recoveryAPIToken(t *testing.T, f *fixture, name, password, code, device string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"Username": name, "Password": password, "TOTPCode": code, "DeviceName": device})
	if err != nil {
		t.Fatal("could not encode API sign-in")
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/sessions", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.sessions.ServeHTTP(w, r)
	var reply struct{ Session auth.Session }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Session.AccessToken == "" {
		t.Fatalf("API sign-in did not issue a token: status %d", w.Code)
	}
	return reply.Session.AccessToken
}
