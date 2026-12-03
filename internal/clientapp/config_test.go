package clientapp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/syncignore"
)

func writeCLIConfig(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "client.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunWithConfigClientAndCompatibilityCommands(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			io.WriteString(w, `{"RetCode":0,"Message":"success"}`)
		case "/v1/sessions":
			var got struct{ Username, Password, DeviceName string }
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got.Username != "alice" || got.DeviceName != "cli" || got.Password != "stdin-secret" {
				t.Error("login did not use the configured options or credentials from stdin")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			io.WriteString(w, `{"RetCode":0}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remote.Close()
	config := writeCLIConfig(t, map[string]any{
		"defaults": map[string]any{"server": remote.URL, "data-dir": filepath.Join(t.TempDir(), "data")},
		"commands": map[string]any{
			"login": map[string]any{"username": "alice", "device-name": "cli", "password-stdin": true},
		},
	})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"login", "--config", config}, `{"RetCode":0}`},
		{[]string{"--machine", "--config", config, "check-server"}, "{}"},
		{[]string{"--config", config, "--machine", "check-server"}, "{}"},
		{[]string{"--config=" + config, "init"}, ""},
		{[]string{"integrity", "check", "--config", config}, "issues=0"},
	} {
		var output, logs bytes.Buffer
		err := Run(t.Context(), tc.args, strings.NewReader("stdin-secret\n"), &output, &logs, BuildInfo{})
		if err != nil || !strings.Contains(output.String(), tc.want) || strings.Contains(logs.String(), "stdin-secret") {
			t.Fatalf("%v output = %q, error = %v, logs = %q; want %q", tc.args, output.String(), err, logs.String(), tc.want)
		}
		if tc.args[0] == "--machine" && logs.Len() != 0 {
			t.Fatalf("machine logs = %q", logs.String())
		}
	}
	if err := run(t.Context(), []string{"--config", config, "metadata", "migrate"}, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "only available in filecloud-server") {
		t.Fatalf("client compatibility unexpectedly permits metadata migration: %v", err)
	}
}

func TestRunWithConfigLibraryFlagPresence(t *testing.T) {
	config := writeCLIConfig(t, map[string]any{
		"defaults": map[string]any{"client-dir": "client-state", "worktree": "worktree", "commit": strings.Repeat("a", 64)},
		"commands": map[string]any{
			"library history inspect": map[string]any{"page-size": 100},
			"library restore":         map[string]any{"confirm": "0123456789ab"},
		},
	})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--config", config, "library", "history", "inspect"}, "directory pagination requires --path"},
		{[]string{"library", "restore", "--config=" + config}, "--confirm cannot combine with --commit or --path"},
	} {
		err := run(t.Context(), tc.args, nil, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v = %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestRunWithConfigMachineFailureIsRedacted(t *testing.T) {
	const canary = "private-config-value"
	config := writeCLIConfig(t, map[string]any{"commands": map[string]any{"check-server": map[string]any{"server": map[string]any{"password": canary}}}})
	var stdout, stderr bytes.Buffer
	err := run(t.Context(), []string{"--machine", "check-server", "--config", config}, nil, &stdout, &stderr)
	if err == nil || strings.Contains(err.Error()+stdout.String()+stderr.String(), canary) || stderr.Len() != 0 {
		t.Fatalf("machine failure not redacted: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	var message syncMessage
	if err := json.Unmarshal(stdout.Bytes(), &message); err != nil || message != (syncMessage{Type: "result", Outcome: "failed", Code: "unknown"}) {
		t.Fatalf("machine result = %q, %v", stdout.String(), err)
	}
}

func TestRunWithConfigLibrarySyncFilesOverrideEnvironment(t *testing.T) {
	worktree := t.TempDir()
	for _, name := range []string{"ignore.tmp", "sample.txt", "selected.txt"} {
		writeLibraryIgnoreFile(t, filepath.Join(worktree, name), "content")
	}
	ignore := writeCLIConfig(t, map[string]any{"Patterns": []string{"*.tmp"}})
	selection := writeCLIConfig(t, map[string]any{"Default": false, "Paths": map[string]bool{"ignore.tmp": true, "selected.txt": true}})
	// Invalid environment files prove neither is opened when overridden by JSON.
	envFile := t.TempDir()
	t.Setenv(syncignore.Env, envFile)
	t.Setenv(syncignore.SelectionEnv, envFile)
	for _, tc := range []struct {
		name    string
		options map[string]any
		items   int
	}{
		{"use files", map[string]any{syncignore.Env: ignore, syncignore.SelectionEnv: selection}, 1},
		{"clear paths", map[string]any{syncignore.Env: "", syncignore.SelectionEnv: ""}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := writeCLIConfig(t, map[string]any{
				"defaults": map[string]any{"worktree": worktree},
				"commands": map[string]any{"library check-directory": tc.options},
			})
			var stdout bytes.Buffer
			err := runLibraryWithConfig(t.Context(), []string{"check-directory", "--config", config}, nil, &stdout, io.Discard, libraryClientConfig{checkFilesystem: func(*os.File) error { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ LocalItems int }
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || got.LocalItems != tc.items {
				t.Fatalf("check-directory output = %q, error = %v; want %d items", stdout.String(), err, tc.items)
			}
		})
	}
	if os.Getenv(syncignore.Env) != envFile || os.Getenv(syncignore.SelectionEnv) != envFile {
		t.Fatal("config changed the process environment")
	}
	if err := runLibraryWithConfig(t.Context(), []string{"check-directory", "--worktree", worktree}, nil, io.Discard, io.Discard, libraryClientConfig{}); err == nil || !strings.Contains(err.Error(), "无法读取同步忽略规则") {
		t.Fatalf("no-config command did not use its original environment fallback: %v", err)
	}
}

func TestRunWithConfigLibraryWatchUsesConfiguredIgnore(t *testing.T) {
	t.Setenv(syncignore.Env, "")
	t.Setenv(syncignore.SelectionEnv, "")
	_, aDir, aTree, bDir, bTree, _, _ := newSyncPair(t)
	ignore := writeCLIConfig(t, map[string]any{"Patterns": []string{"*.tmp"}})
	config := writeCLIConfig(t, map[string]any{
		"defaults": map[string]any{"client-dir": aDir, "worktree": aTree, syncignore.Env: ignore},
		"commands": map[string]any{"library watch": map[string]any{"interval": "1h"}},
	})
	writeLibraryIgnoreFile(t, filepath.Join(aTree, "private.tmp"), "ignored")
	writeLibraryIgnoreFile(t, filepath.Join(aTree, "visible"), "synced")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := runLibraryWithConfig(ctx, []string{"watch", "--config", config}, nil, io.Discard, io.Discard, libraryClientConfig{
		checkFilesystem: func(*os.File) error { return nil },
		syncEvent: func(event string) error {
			if event == "scan_completed" {
				cancel()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := syncTestWorktree(t, bDir, bTree); err != nil {
		t.Fatal(err)
	}
	checkLibraryIgnoreFile(t, filepath.Join(bTree, "visible"), "synced")
	checkSelectionAbsent(t, bTree, "private.tmp")
}
