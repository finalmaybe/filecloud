package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestDesktopStagedLogin(t *testing.T) {
	cli := os.Getenv("FILECLOUD_DESKTOP_CLI")
	if cli == "" {
		t.Skip("set FILECLOUD_DESKTOP_CLI to the packaged CLI")
	}
	keyring.MockInit()
	var version struct{ Version, Commit string }
	raw, err := exec.Command(cli, "version").Output()
	must(t, err)
	must(t, json.Unmarshal(raw, &version))
	root := t.TempDir()
	const username, code = "desktop-login", "012345"
	password := newUUID()[:18]
	var expire atomic.Bool
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("POST /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Header.Get("Filecloud-Login-Flow") != "two-step" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 3 || body["Username"] != username || body["DeviceName"] != "test desktop" {
			t.Error("desktop did not send a password-only staged request")
			write(w, http.StatusBadRequest, `{"RetCode":1000}`)
			return
		}
		if body["Password"] != password {
			write(w, http.StatusUnauthorized, `{"RetCode":1001}`)
			return
		}
		write(w, http.StatusAccepted, `{"RetCode":0,"PendingLogin":"opaque-pending"}`)
	})
	mux.HandleFunc("POST /v1/sessions/totp", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || body["PendingLogin"] != "opaque-pending" || body["TOTPCode"] == "" {
			t.Error("desktop did not send only the pending credential and verification code")
			write(w, http.StatusBadRequest, `{"RetCode":1000}`)
			return
		}
		if expire.Swap(false) {
			write(w, http.StatusUnauthorized, `{"RetCode":1004}`)
			return
		}
		if body["TOTPCode"] != code {
			write(w, http.StatusUnauthorized, `{"RetCode":1003}`)
			return
		}
		write(w, http.StatusOK, `{"RetCode":0,"Session":{"UserId":"8cdf454e-c79f-42bf-9d11-14b5e5f2723a","AccessToken":"sample-session"}}`)
	})
	mux.HandleFunc("GET /v1/libraries", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sample-session" {
			t.Error("catalog did not use the verified session")
			write(w, http.StatusUnauthorized, `{"RetCode":1001}`)
			return
		}
		write(w, http.StatusOK, `{"RetCode":0,"Message":"success","Libraries":[],"NextPageToken":""}`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	workspace, err := newWorkspace(filepath.Join(root, "workspace"), cli, version.Version, version.Commit)
	must(t, err)
	start := func(password string) (bool, error) {
		return workspace.StartLogin(server.URL, username, password, "test desktop")
	}
	startMFA := func() {
		t.Helper()
		needsCode, err := start(password)
		must(t, err)
		if !needsCode || workspace.Snapshot().SignedIn || workspace.Snapshot().CatalogSession {
			t.Fatal("password stage issued a desktop session or did not request verification")
		}
	}
	if needsCode, err := start("wrong-password"); needsCode || !errors.Is(err, commandError("login_credentials")) {
		t.Fatal("wrong password did not stay on the account step")
	}
	if err := workspace.CompleteLogin(""); !errors.Is(err, commandError("login_expired")) {
		t.Fatal("verification worked without a pending desktop login")
	}
	startMFA()
	workspace.CancelLogin()
	if err := workspace.CompleteLogin(""); !errors.Is(err, commandError("login_expired")) {
		t.Fatal("desktop could continue a cancelled login")
	}
	startMFA()
	expire.Store(true)
	if err := workspace.CompleteLogin("invalid"); !errors.Is(err, commandError("login_expired")) {
		t.Fatal("an expired desktop login did not request a new password step")
	}
	startMFA()
	if err := workspace.CompleteLogin("invalid"); !errors.Is(err, commandError("totp_required")) || workspace.Snapshot().SignedIn {
		t.Fatal("wrong code did not leave the desktop login pending")
	}
	must(t, workspace.CompleteLogin(code))
	if !workspace.Snapshot().SignedIn || !workspace.Snapshot().CatalogSession {
		t.Fatal("valid code did not establish the desktop session")
	}
	if err := workspace.CompleteLogin(code); !errors.Is(err, commandError("login_expired")) {
		t.Fatal("completed desktop login was replayable")
	}
}
