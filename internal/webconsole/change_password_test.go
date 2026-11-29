package webconsole_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
)

const changePasswordRoute = "/user-settings/security/password"

func TestUserSettingsChangePassword(t *testing.T) {
	for _, tc := range []struct {
		name, language, heading, notice, lengthHint string
		legacyPassword, newPassword                 string
		admin                                       bool
	}{
		{"user", "en", "Change password", "Password changed. Sign in again with your new password.", "The new password must be 6–18 characters long.", "old!!", " e\u0301🙂界 ", false},
		{"administrator", "zh-CN", "修改密码", "密码已修改。请使用新密码重新登录。", "新密码须为 6–18 个字符。", strings.Repeat("界", 341) + " ", strings.Repeat("🙂", 18), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDriveWithFixture(newFixtureWithPassword(t, tc.legacyPassword))
			f := d.fixture
			f.acceptLanguage = tc.language
			if tc.admin {
				f.config.AdminUsers = []string{"observer"}
				f.mount()
			}
			firstCookie := f.cookie
			f.login()
			secondCookie := f.cookie
			settings := f.req("GET", "/user-settings/security", nil)
			for _, marker := range []string{
				`action="` + changePasswordRoute + `"`, tc.heading,
				`name="username" value="observer" autocomplete="username" hidden`,
				`name="current_password" type="password" autocomplete="current-password" required>`,
				`name="new_password" type="password" autocomplete="new-password" aria-describedby="new-password-hint" pattern="[\s\S]{6,18}" required>`,
				`name="confirm_password" type="password" autocomplete="new-password" aria-describedby="new-password-hint" pattern="[\s\S]{6,18}" required>`,
				tc.lengthHint,
			} {
				if settings.Code != http.StatusOK || !strings.Contains(settings.Body.String(), marker) {
					t.Fatal("settings did not show the localized password manager-friendly form")
				}
			}

			payload, err := json.Marshal(map[string]string{"Username": "observer", "Password": f.pass, "DeviceName": "cli"})
			if err != nil {
				t.Fatal("could not encode CLI login")
			}
			cliReq := httptest.NewRequest(http.MethodPost, "/v1/sessions", strings.NewReader(string(payload)))
			cliReq.Header.Set("Content-Type", "application/json")
			cliLogin := httptest.NewRecorder()
			f.sessions.ServeHTTP(cliLogin, cliReq)
			var cli struct{ Session auth.Session }
			if cliLogin.Code != http.StatusOK || json.Unmarshal(cliLogin.Body.Bytes(), &cli) != nil || cli.Session.AccessToken == "" {
				t.Fatal("CLI sign-in failed")
			}
			cliStatus := func() int {
				r := httptest.NewRequest(http.MethodGet, origin+"/v1/libraries", nil)
				r.Header.Set("Authorization", "Bearer "+cli.Session.AccessToken)
				w := httptest.NewRecorder()
				f.config.Catalog.ServeHTTP(w, r)
				return w.Code
			}
			if cliStatus() != http.StatusOK {
				t.Fatal("CLI session was not active before change")
			}
			d.call(http.StatusCreated, "LOCK", "new", lockInfo)

			const otherName = "second"
			otherPassword := rand.Text()[:18]
			if err := f.sessions.SetAccountPassword(t.Context(), otherName, otherPassword, "test", true); err != nil {
				t.Fatal("could not create other account")
			}
			other, err := f.db.FindUserByUsername(t.Context(), otherName)
			if err != nil {
				t.Fatal(err)
			}
			otherSession, _, err := f.sessions.StartBrowserLogin(t.Context(), otherName, otherPassword, "test")
			if err != nil {
				t.Fatal("other account sign-in failed")
			}
			var sessionsBefore int
			if err := f.db.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM access_tokens WHERE user_id = ?`, d.owner).Scan(&sessionsBefore); err != nil {
				t.Fatal(err)
			}

			w := f.req("POST", changePasswordRoute+"?username="+otherName, url.Values{
				"current_password": {f.pass}, "new_password": {tc.newPassword}, "confirm_password": {tc.newPassword},
				"username": {otherName}, "user_id": {other.ID},
			})
			location := w.Header().Get("Location")
			if w.Code != http.StatusSeeOther || location != "/login?done=password-change" {
				t.Fatalf("password change status = %d, want redirect to sign-in with success notice", w.Code)
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatal("password change must only clear the session cookie")
			}
			cookie := cookies[0]
			if cookie.Name != auth.BrowserCookieName || cookie.Value != "" || cookie.MaxAge != -1 || !cookie.Expires.Before(time.Now()) ||
				cookie.Path != "/" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
				t.Fatal("password change did not expire the session cookie with the existing cookie policy")
			}
			var sessionsAfter int
			if err := f.db.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM access_tokens WHERE user_id = ?`, d.owner).Scan(&sessionsAfter); err != nil {
				t.Fatal(err)
			}
			if sessionsAfter != sessionsBefore {
				t.Fatal("password change unexpectedly issued a new session")
			}
			for _, old := range []*http.Cookie{firstCookie, secondCookie} {
				f.cookie = old
				if w := f.req("GET", "/libraries", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
					t.Fatal("an existing Web session still works")
				}
			}
			if cliStatus() != http.StatusUnauthorized {
				t.Fatal("an existing CLI session still works")
			}
			d.call(http.StatusUnauthorized, "GET", "new", "")
			var lockCount int
			if err := f.db.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM dav_locks WHERE credential = ?`, d.id).Scan(&lockCount); err != nil || lockCount != 0 {
				t.Fatal("password change did not release the WebDAV lock")
			}
			if after, err := f.db.FindUserByID(t.Context(), other.ID); err != nil || after != other {
				t.Fatal("password change modified the other account")
			}
			if id, err := f.sessions.BrowserUser(t.Context(), otherSession.AccessToken); err != nil || id != other.ID {
				t.Fatal("password change revoked the other account's session")
			}

			f.cookie = nil
			if w := f.req("GET", location, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `role="status">`+tc.notice) {
				t.Fatal("sign-in page did not show the localized success notice")
			}
			f.acceptLanguage = "en"
			if w := f.req("POST", "/login", url.Values{"username": {"observer"}, "password": {f.pass}}); w.Code != http.StatusUnauthorized ||
				!strings.Contains(w.Body.String(), `role="alert">Incorrect username or password.`) || w.Header().Get("Set-Cookie") != "" {
				t.Fatal("old password worked or ordinary sign-in error semantics changed")
			}
			w = f.req("POST", "/login", url.Values{"username": {"observer"}, "password": {tc.newPassword}})
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/libraries" || len(w.Result().Cookies()) != 1 {
				t.Fatal("new password could not sign in")
			}
			f.cookie = w.Result().Cookies()[0]
			if w := f.req("GET", "/libraries/"+d.lib, nil); w.Code != http.StatusOK {
				t.Fatal("account lost access to its library after changing password")
			}
			if tc.admin {
				if w := f.req("GET", "/accounts", nil); w.Code != http.StatusOK {
					t.Fatal("account lost administrator access after changing password")
				}
			}
		})
	}
}

func TestUserSettingsChangePasswordRejectsInvalidInput(t *testing.T) {
	f := newFixture(t)
	f.acceptLanguage = "en"
	fresh := rand.Text()[:18]
	if w := f.req("POST", changePasswordRoute, url.Values{"current_password": {f.pass}, "new_password": {fresh}, "confirm_password": {fresh}}); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous password change = %d, want 401", w.Code)
	}
	f.login()
	if w := f.req("POST", changePasswordRoute, nil); w.Code != http.StatusForbidden {
		t.Fatalf("password change without Origin = %d, want 403", w.Code)
	}
	before, err := f.db.FindUserByUsername(t.Context(), "observer")
	if err != nil {
		t.Fatal(err)
	}
	const badCurrentLength = "The current password must be 1–1024 bytes long."
	const badNewLength = "The new password must be 6–18 characters long."
	const mismatch = "The new passwords do not match."
	for _, tc := range []struct {
		name, current, next, confirm, message string
	}{
		{"empty current", "", fresh, fresh, badCurrentLength},
		{"oversized current", strings.Repeat("界", 342), fresh, fresh, badCurrentLength},
		{"empty new", f.pass, "", "", badNewLength},
		{"five code points", f.pass, "界界界界界", "界界界界界", badNewLength},
		{"nineteen code points", f.pass, strings.Repeat("🙂", 19), strings.Repeat("🙂", 19), badNewLength},
		{"invalid UTF-8", f.pass, "abcde\xff", "abcde\xff", badNewLength},
		{"missing confirmation", f.pass, fresh, "", mismatch},
		{"different confirmation", f.pass, fresh, rand.Text(), mismatch},
		{"incorrect current", rand.Text(), fresh, fresh, "The current password is incorrect."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.req("POST", changePasswordRoute, url.Values{
				"current_password": {tc.current}, "new_password": {tc.next}, "confirm_password": {tc.confirm},
			})
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `role="alert">`+tc.message) {
				t.Fatalf("password change = %d, want a 400 with localized feedback", w.Code)
			}
			if w.Header().Get("Set-Cookie") != "" || w.Header().Get("Location") != "" {
				t.Fatal("failed password change redirected or changed the session cookie")
			}
			for _, password := range []string{tc.current, tc.next, tc.confirm} {
				if password != "" && strings.Contains(w.Body.String(), password) {
					t.Fatal("failed password change reflected a password")
				}
			}
			if after, err := f.db.FindUserByID(t.Context(), before.ID); err != nil || after != before {
				t.Fatal("failed password change modified the account")
			}
			if w := f.req("GET", "/user-settings", nil); w.Code != http.StatusOK {
				t.Fatal("failed password change revoked the browser session")
			}
		})
	}
}
