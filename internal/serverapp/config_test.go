package serverapp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

func writeCLIConfig(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "server.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunWithConfigServerCommands(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	config := writeCLIConfig(t, map[string]any{
		"defaults": map[string]any{"data-dir": dataDir},
		"commands": map[string]any{
			"init":             map[string]any{"metadata-backend": "sqlite"},
			"user add":         map[string]any{"username": "alice", "password-stdin": true},
			"gc":               map[string]any{"dry-run": true, "grace-period": "48h"},
			"metadata migrate": map[string]any{"to": "postgres", "dry-run": true, storage.PostgresDSNFileEnv: ""},
		},
	})
	for _, tc := range []struct {
		args []string
		out  string
	}{
		{[]string{"init", "--config", config}, ""},
		{[]string{"--config=" + config, "user", "add"}, "user add: alice"},
		{[]string{"integrity", "check", "--config=" + config}, "issues=0"},
		{[]string{"gc", "--config", config}, "objects="},
	} {
		var output bytes.Buffer
		if err := Run(t.Context(), "filecloud-server", tc.args, strings.NewReader("test-password\n"), &output, io.Discard, BuildInfo{}); err != nil || !strings.Contains(output.String(), tc.out) {
			t.Fatalf("%v = %q, %v; want %q", tc.args, output.String(), err, tc.out)
		}
	}
	err := Run(t.Context(), "filecloud-server", []string{"metadata", "migrate", "--config", config}, nil, io.Discard, io.Discard, BuildInfo{})
	if err == nil || !strings.Contains(err.Error(), "PostgreSQL metadata requires "+storage.PostgresDSNFileEnv) {
		t.Fatalf("migration did not reach existing destination validation: %v", err)
	}
}

func TestRunWithConfigPostgresDSNFilePrecedence(t *testing.T) {
	const canary = "dsn-secret-canary"
	secret := filepath.Join(t.TempDir(), "private-dsn-path")
	if err := os.WriteFile(secret, []byte("host=localhost dbname=filecloud sslmode=disable password="+canary), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "missing-dsn")
	t.Setenv(storage.PostgresDSNFileEnv, envFile)
	dataDir := filepath.Join(t.TempDir(), "data")
	config := writeCLIConfig(t, map[string]any{
		"defaults": map[string]any{"data-dir": dataDir, "metadata-backend": "postgres", storage.PostgresDSNFileEnv: secret},
	})
	var logs bytes.Buffer
	err := Run(t.Context(), "filecloud-server", []string{"init", "--config", config}, nil, io.Discard, &logs, BuildInfo{})
	if err == nil || !strings.Contains(err.Error(), "sslmode=verify-full") {
		t.Fatalf("configured DSN file did not reach TLS validation: %v", err)
	}
	if got := err.Error() + logs.String(); strings.Contains(got, secret) || strings.Contains(got, canary) {
		t.Fatalf("DSN diagnostics exposed config: %q", got)
	}
	if got := os.Getenv(storage.PostgresDSNFileEnv); got != envFile {
		t.Fatal("config changed the process environment")
	}
	err = Run(t.Context(), "filecloud-server", []string{"init", "--data-dir", dataDir, "--metadata-backend", "postgres"}, nil, io.Discard, io.Discard, BuildInfo{})
	if err == nil || !strings.Contains(err.Error(), "readable regular file") {
		t.Fatalf("no-config command did not use its original environment fallback: %v", err)
	}
}

func TestRunWithConfigServeAdminFlagsReplaceGroup(t *testing.T) {
	dataDir := t.TempDir()
	config := writeCLIConfig(t, map[string]any{
		"defaults": map[string]any{"data-dir": dataDir},
		"commands": map[string]any{
			"user add": map[string]any{"username": "alice", "password-stdin": true},
			"serve": map[string]any{
				"listen": "127.0.0.1:0", "site-url": "https://example.test", "gc-at": "off",
				"web-admin-user": []string{"alice", "missing-admin"},
			},
		},
	})
	for _, command := range [][]string{{"init"}, {"user", "add"}} {
		if err := Run(t.Context(), "filecloud-server", append(command, "--config", config), strings.NewReader("test-password\n"), io.Discard, io.Discard, BuildInfo{}); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"serve", "--config", config}
	if err := Run(t.Context(), "filecloud-server", args, nil, io.Discard, io.Discard, BuildInfo{}); err == nil || !strings.Contains(err.Error(), "Web administrator must already exist") {
		t.Fatalf("serve should validate both configured administrators: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := Run(ctx, "filecloud-server", append(args, "--web-admin-user=alice"), nil, w, io.Discard, BuildInfo{})
		w.CloseWithError(err)
		done <- err
	}()
	defer func() {
		cancel()
		r.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if line, err := bufio.NewReader(r).ReadString('\n'); err != nil || !strings.HasPrefix(line, "listening on 127.0.0.1:") {
		t.Fatalf("serve did not start after replacing the administrator array: %q, %v", line, err)
	}
}
