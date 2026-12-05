package serverapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestRunServerCommandContract(t *testing.T) {
	build := BuildInfo{Version: "v1.2.3", Commit: "0123456789abcdef", BuildDate: "2026-08-16T00:00:00Z"}
	var stdout bytes.Buffer
	if err := Run(t.Context(), "filecloud-server", []string{"version"}, strings.NewReader(""), &stdout, io.Discard, build); err != nil {
		t.Fatalf("Run(version): %v", err)
	}
	var got BuildInfo
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode version output %q: %v", stdout.String(), err)
	}
	if got != build {
		t.Fatalf("version output = %+v, want %+v", got, build)
	}

	for _, command := range []string{"login", "logout", "library"} {
		err := Run(t.Context(), "filecloud-server", []string{command}, strings.NewReader(""), io.Discard, io.Discard, build)
		if err == nil || err.Error() != `unknown command "`+command+`"` {
			t.Errorf("Run(%q) error = %v, want unknown command", command, err)
		}
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{want: "usage: filecloud-server <version|init|serve|gc|integrity|user|metadata>"},
		{args: []string{"version", "extra"}, want: "usage: filecloud-server version"},
		{args: []string{"init"}, want: "usage: filecloud-server init"},
		{args: []string{"serve"}, want: "usage: filecloud-server serve"},
		{args: []string{"serve", "--data-dir", ".", "--site-url="}, want: "--site-url: use http:// or https://"},
		{args: []string{"serve", "--data-dir", ".", "--web-admin-user", "admin"}, want: "--web-admin-user requires --site-url"},
		{args: []string{"serve", "--data-dir", ".", "--history-global-capacity", "0"}, want: "history limits must be positive"},
		{args: []string{"serve", "--data-dir", ".", "--history-user-capacity", "-1"}, want: "history limits must be positive"},
		{args: []string{"serve", "--public-origin", "https://cloud.example"}, want: "flag provided but not defined: -public-origin"},
		{args: []string{"serve", "--web-origin", "https://cloud.example"}, want: "flag provided but not defined: -web-origin"},
		{args: []string{"serve", "--dav-origin", "https://cloud.example"}, want: "flag provided but not defined: -dav-origin"},
		{args: []string{"gc"}, want: "usage: filecloud-server gc"},
		{args: []string{"integrity"}, want: "usage: filecloud-server integrity"},
		{args: []string{"user"}, want: "usage: filecloud-server user"},
	} {
		err := Run(t.Context(), "filecloud-server", test.args, strings.NewReader(""), io.Discard, io.Discard, build)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("Run(%q) error = %v, want %q", test.args, err, test.want)
		}
	}
}

func TestRunUserValidatesNewPassword(t *testing.T) {
	ctx := t.Context()
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := storage.Init(ctx, dataDir); err != nil {
		t.Fatal(err)
	}
	const username = "test-user"
	for _, tc := range []struct{ operation, password, lineEnding string }{
		{"add", " e\u0301🙂界 ", "\r\n"},
		{"reset-password", strings.Repeat("🙂", 18), "\n"},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			args := []string{"user", tc.operation, "--data-dir", dataDir, "--username", username, "--password-stdin"}
			for _, invalid := range []struct{ name, password string }{
				{"too short", strings.Repeat("界", 5)},
				{"too long", strings.Repeat("🙂", 19)},
				{"invalid UTF-8", "abcde\xff"},
			} {
				t.Run(invalid.name, func(t *testing.T) {
					err := Run(ctx, "filecloud-server", args, strings.NewReader(invalid.password+"\n"), io.Discard, io.Discard, BuildInfo{})
					if !errors.Is(err, auth.ErrInvalidNewPassword) {
						t.Fatalf("user command error = %v, want invalid new password", err)
					}
				})
			}
			if err := Run(ctx, "filecloud-server", args, strings.NewReader(tc.password+tc.lineEnding), io.Discard, io.Discard, BuildInfo{}); err != nil {
				t.Fatal(err)
			}
			store, err := storage.OpenForServe(ctx, dataDir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			}()
			user, err := store.FindUserByUsername(ctx, username)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := auth.VerifyPassword([]byte(tc.password), user.PasswordHash, auth.DefaultParams()); err != nil || !ok {
				t.Fatal("the exact supplied password did not verify after the user command")
			}
		})
	}
}

func TestRunLogsOneLifecyclePairWithoutSensitivePaths(t *testing.T) {
	sensitivePath := t.TempDir() + "/private/metadata.db"
	var logs bytes.Buffer
	err := Run(t.Context(), "filecloud-server", []string{"serve", "--data-dir", sensitivePath, "--listen", "127.0.0.1:0"},
		strings.NewReader(""), io.Discard, &logs, BuildInfo{})
	if err == nil {
		t.Fatal("Run(serve) unexpectedly succeeded")
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines = %q, want one start/completion pair", lines)
	}
	for index, line := range lines {
		var event map[string]string
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("decode log line %d %q: %v", index, line, err)
		}
		if event["command"] != "serve" {
			t.Errorf("log command = %q, want serve", event["command"])
		}
	}
	if strings.Contains(logs.String(), sensitivePath) || strings.Contains(logs.String(), "metadata.db") {
		t.Fatalf("logs exposed internal path: %q", logs.String())
	}
}

func TestServeListenFailurePreservesRetention(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := storage.Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	err = Run(ctx, "filecloud-server", []string{"serve", "--data-dir", dir, "--listen", occupied.Addr().String(), "--trash-days", "7"}, nil, io.Discard, io.Discard, BuildInfo{})
	if err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("serve: %v", err)
	}
	s, err := storage.OpenForServe(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defaults, err := s.Defaults(ctx)
	if err != nil || defaults.TrashDays != 30 {
		t.Fatalf("saved defaults: %+v, %v", defaults, err)
	}
}

func TestServerSafetyDefaults(t *testing.T) {
	if _defaultListen != "127.0.0.1:8080" {
		t.Fatalf("default listen = %q, want loopback", _defaultListen)
	}
	if _defaultGlobalKDFCapacity != 2 || _defaultSourceIPKDFCapacity != 1 || _defaultUsernameKDFCapacity != 1 {
		t.Fatalf("KDF concurrency defaults = %d/%d/%d, want 2/1/1",
			_defaultGlobalKDFCapacity, _defaultSourceIPKDFCapacity, _defaultUsernameKDFCapacity)
	}
	if _requestReadPeriod != 30*time.Second || _shutdownPeriod != 5*time.Second {
		t.Fatalf("request/shutdown defaults = %s/%s, want 30s/5s", _requestReadPeriod, _shutdownPeriod)
	}
}

func TestOwnershipLossAbortsRequestsDuringGracefulShutdown(t *testing.T) {
	parent, shutdown := context.WithCancel(t.Context())
	lost := make(chan struct{})
	service, requests, release := serveContexts(parent, lost)
	defer release()
	shutdown()
	<-service.Done()
	if requests.Err() != nil {
		t.Fatal("ordinary shutdown did not drain requests")
	}
	close(lost)
	select {
	case <-requests.Done():
	case <-time.After(time.Second):
		t.Fatal("ownership loss did not cancel draining requests")
	}
}

func TestRequestTrackerStopsNewWorkAndDrainsActiveRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	requestDone := make(chan struct{})
	tracker := newRequestTracker(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	go func() {
		defer close(requestDone)
		defer func() {
			if recovered := recover(); recovered != nil {
				t.Errorf("request panic: %v", recovered)
			}
		}()
		tracker.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-started

	tracker.stop()
	rejected := httptest.NewRecorder()
	tracker.ServeHTTP(rejected, httptest.NewRequest(http.MethodGet, "/", nil))
	if rejected.Code != http.StatusServiceUnavailable {
		t.Fatalf("request after stop status = %d, want %d", rejected.Code, http.StatusServiceUnavailable)
	}
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		defer func() {
			if recovered := recover(); recovered != nil {
				t.Errorf("wait panic: %v", recovered)
			}
		}()
		tracker.wait()
	}()
	select {
	case <-waitDone:
		t.Fatal("tracker drained before active request completed")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-requestDone
	<-waitDone
}

func TestResetTOTPRequiresStoppedServerAndIsSeparateFromPasswordReset(t *testing.T) {
	const username = "alice"
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := storage.Init(t.Context(), dataDir); err != nil {
		t.Fatal(err)
	}
	command := func(stdin, operation string, flags ...string) error {
		args := append([]string{"user", operation, "--data-dir", dataDir, "--username", username}, flags...)
		return Run(t.Context(), "filecloud-server", args, strings.NewReader(stdin), io.Discard, io.Discard, BuildInfo{})
	}
	withStore := func(check func(*storage.Store)) {
		t.Helper()
		store, err := storage.OpenForServe(t.Context(), dataDir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		check(store)
	}
	if err := command("initial-pass\n", "add", "--password-stdin"); err != nil {
		t.Fatal("could not create test account")
	}
	now := time.Now().UTC()
	const device = "existing device"
	oldDigest := [32]byte{1}
	withStore(func(store *storage.Store) {
		user, err := store.FindUserByUsername(t.Context(), username)
		if err != nil {
			t.Fatal(err)
		}
		secret := []byte("12345678901234567890")
		if err := store.PrepareTOTP(t.Context(), user, secret, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err := store.EnableTOTP(t.Context(), user, secret, now.Unix()/30, now); err != nil {
			t.Fatal(err)
		}
		if err := command("", "reset-totp"); err == nil || !strings.Contains(err.Error(), "locked") {
			t.Fatal("reset-totp did not refuse a data directory held by the running server")
		}
	})
	if err := command("replace-pass\n", "reset-password", "--password-stdin"); err != nil {
		t.Fatal("could not reset account password")
	}
	withStore(func(store *storage.Store) {
		sessions, err := auth.NewHandler(store, nil, auth.HandlerConfig{})
		if err != nil {
			t.Fatal(err)
		}
		if session, pending, err := sessions.StartBrowserLogin(t.Context(), username, "replace-pass", "test"); err != nil || pending == "" || session.AccessToken != "" {
			t.Fatal("ordinary password reset bypassed MFA")
		}
		user, err := store.FindUserByUsername(t.Context(), username)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateSession(t.Context(), user.ID, oldDigest, device, now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	})
	if err := command("", "reset-totp"); err != nil {
		t.Fatal("stopped-server reset-totp failed")
	}
	withStore(func(store *storage.Store) {
		if _, err := store.FindActiveSession(t.Context(), oldDigest, time.Now()); !errors.Is(err, storage.ErrSessionNotFound) {
			t.Fatal("reset-totp left an existing session active")
		}
		sessions, err := auth.NewHandler(store, nil, auth.HandlerConfig{})
		if err != nil {
			t.Fatal(err)
		}
		if session, pending, err := sessions.StartBrowserLogin(t.Context(), username, "replace-pass", "test"); err != nil || pending != "" || session.AccessToken == "" {
			t.Fatal("password-only sign-in did not work after explicit reset-totp")
		}
	})
}
