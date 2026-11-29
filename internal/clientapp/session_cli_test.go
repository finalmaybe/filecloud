package clientapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
)

func TestUserCommandsReadPasswordFromStdinWithoutDisclosure(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := storage.Init(t.Context(), dataDir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"user", "add", "--data-dir", dataDir, "--username", "A\u030Alice", "--password-stdin"}
	if err := run(t.Context(), args, strings.NewReader("first password\n"), &stdout, &stderr); err != nil {
		t.Fatalf("user add: %v", err)
	}
	if !strings.Contains(stdout.String(), "Ålice") {
		t.Fatalf("user add output = %q, want NFC username", stdout.String())
	}
	for _, output := range []string{stdout.String(), stderr.String()} {
		if strings.Contains(output, "first password") || strings.Contains(output, "$argon2") {
			t.Fatalf("user command disclosed password material: %q", output)
		}
	}

	err := run(t.Context(), []string{"user", "add", "--data-dir", dataDir, "--username", "åLICE", "--password-stdin"},
		strings.NewReader("other password\n"), io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "username already exists") {
		t.Fatalf("canonical duplicate error = %v", err)
	}

	stdout.Reset()
	const replacement = "reset test secret"
	if err := run(t.Context(), []string{"user", "reset-password", "--data-dir", dataDir, "--username", "ÅLICE", "--password-stdin"},
		strings.NewReader(replacement+"\n"), &stdout, &stderr); err != nil {
		t.Fatalf("reset-password: %v", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), replacement) || strings.Contains(stdout.String()+stderr.String(), "$argon2") {
		t.Fatal("reset-password disclosed password material")
	}
}

func TestLoginAndLogoutCommands(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := storage.Init(t.Context(), dataDir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	store, err := storage.OpenForServe(t.Context(), dataDir)
	if err != nil {
		t.Fatalf("OpenForServe: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	params := auth.Params{Memory: 64, Iterations: 1, Parallelism: 1, SaltLength: 8, KeyLength: 16}
	const legacyPassword = "old!"
	hash, err := auth.HashPassword([]byte(legacyPassword), params, bytes.NewReader(bytes.Repeat([]byte{1}, 32)))
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if err := store.CreateUser(t.Context(), storage.User{ID: "user-id", Username: "alice", PasswordHash: hash}, time.Now()); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	handler, err := auth.NewHandler(store, log.New(io.Discard, "", 0), auth.HandlerConfig{
		Params: params,
		Random: bytes.NewReader(bytes.Repeat([]byte{2}, 256)),
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()

	var output bytes.Buffer
	if err := run(t.Context(), []string{"login", "--server", server.URL, "--username", "alice", "--device-name", "laptop", "--password-stdin"},
		strings.NewReader(legacyPassword+"\n"), &output, io.Discard); err != nil {
		t.Fatalf("login: %v", err)
	}
	var response struct {
		Session struct{ AccessToken string }
	}
	if err := json.Unmarshal(output.Bytes(), &response); err != nil || response.Session.AccessToken == "" {
		t.Fatalf("login output token present = %v, decode error = %v", response.Session.AccessToken != "", err)
	}
	if err := run(t.Context(), []string{"logout", "--server", server.URL, "--token-stdin"},
		strings.NewReader(response.Session.AccessToken+"\n"), io.Discard, io.Discard); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if err := run(t.Context(), []string{"logout", "--server", server.URL, "--token-stdin"},
		strings.NewReader(response.Session.AccessToken+"\n"), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("reused logout error = %v, want 401", err)
	}
}

func TestSessionResponseCloseErrorsAreReturned(t *testing.T) {
	closeErr := errors.New("close unavailable")
	if err := closeResponseError("login", closeErr); !errors.Is(err, closeErr) || !strings.Contains(err.Error(), "close login response") {
		t.Fatalf("closeResponseError = %v", err)
	}
	if err := closeResponseError("logout", nil); err != nil {
		t.Fatalf("nil closeResponseError = %v", err)
	}
}

func TestServerURLRequiresHTTPSExceptLoopback(t *testing.T) {
	for _, accepted := range []string{"https://example.com", "http://127.0.0.1:8080", "http://[::1]:8080", "http://localhost:8080"} {
		if _, err := validateServerURL(accepted); err != nil {
			t.Errorf("validateServerURL(%q): %v", accepted, err)
		}
	}
	for _, rejected := range []string{"http://example.com", "ftp://localhost", "https://user@example.com", "https://example.com/path"} {
		if _, err := validateServerURL(rejected); err == nil {
			t.Errorf("validateServerURL(%q) unexpectedly succeeded", rejected)
		}
	}
}

func TestLoginTOTPViaStdinAndMachineMode(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := storage.Init(t.Context(), dataDir); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenForServe(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	params := auth.Params{Memory: 64, Iterations: 1, Parallelism: 1, SaltLength: 8, KeyLength: 16}
	const password = " test pass "
	hash, err := auth.HashPassword([]byte(password), params, nil)
	if err != nil {
		t.Fatal(err)
	}
	user := storage.User{ID: "user-id", Username: "alice", PasswordHash: hash}
	// RFC 6238 Appendix B (T=37037037), truncated to six digits with a leading zero.
	now := time.Unix(1111111111, 0)
	const code = "050471"
	secret := []byte("12345678901234567890")
	if err := store.CreateUser(t.Context(), user, now); err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareTOTP(t.Context(), user, secret, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.EnableTOTP(t.Context(), user, secret, now.Unix()/30-1, now); err != nil {
		t.Fatal(err)
	}
	handler, err := auth.NewHandler(store, nil, auth.HandlerConfig{Params: params, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	args := []string{"login", "--server", server.URL, "--username", "alice", "--device-name", "CLI", "--password-stdin"}
	var out, logs bytes.Buffer
	if err := run(t.Context(), args, strings.NewReader(password+"\n"), &out, &logs); !errors.Is(err, errLoginTOTPCode) || out.Len() != 0 {
		t.Fatal("normal CLI did not report missing TOTP code without a token")
	}
	machine := append([]string{"--machine"}, args...)
	if err := run(t.Context(), machine, strings.NewReader(password), &out, &logs); err == nil || !strings.Contains(out.String(), `"code":"totp_required"`) {
		t.Fatal("machine CLI did not report the TOTP requirement")
	}
	out.Reset()
	machine = append(machine, "--totp-stdin")
	input := password + "\r\n" + code + "\r\n"
	if err := run(t.Context(), machine, strings.NewReader(input), &out, &logs); err != nil {
		t.Fatal("machine CLI could not sign in with a fresh code")
	}
	var reply struct{ Session auth.Session }
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.Session.AccessToken == "" {
		t.Fatal("machine CLI did not return an API session")
	}
	out.Reset()
	if err := run(t.Context(), append(args, "--totp-stdin"), strings.NewReader(input), &out, &logs); !errors.Is(err, errLoginTOTPCode) || out.Len() != 0 {
		t.Fatal("replaying the TOTP code issued another CLI session")
	}
	if strings.Contains(logs.String(), password) || strings.Contains(logs.String(), code) {
		t.Fatal("CLI logs exposed credentials")
	}
}
