package serverapp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/testutil/pgtest"
)

func TestPostgresNoTLSCommandHelp(t *testing.T) {
	for _, command := range [][]string{
		{"init"}, {"serve"}, {"user", "add"}, {"user", "reset-password"}, {"user", "reset-totp"}, {"gc"}, {"integrity", "check"},
	} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			var output bytes.Buffer
			err := Run(t.Context(), "filecloud-server", append(command, "--help"), nil, io.Discard, &output, BuildInfo{})
			if !errors.Is(err, flag.ErrHelp) || !strings.Contains(output.String(), "-postgres-no-tls") {
				t.Fatalf("help omitted postgres-no-tls: %v\n%s", err, &output)
			}
		})
	}
}

func TestPostgresNoTLSCommandsOverTCP(t *testing.T) {
	address := os.Getenv("FILECLOUD_TEST_POSTGRES_TCP")
	if address == "" {
		t.Skip("requires FILECLOUD_TEST_POSTGRES_TCP for the disposable server with TLS disabled")
	}
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSSLNEGOTIATION", "")
	secret := filepath.Join(t.TempDir(), "dsn")
	t.Setenv("FILECLOUD_POSTGRES_DSN_FILE", secret)
	useNewDatabase := func() {
		t.Helper()
		u, err := url.Parse(pgtest.NewDatabase(t))
		if err != nil {
			t.Fatal("invalid PostgreSQL test fixture DSN")
		}
		u.Host = address
		query := u.Query()
		query.Del("host")
		query.Set("sslmode", "verify-full")
		query.Set("sslrootcert", "")
		u.RawQuery = query.Encode()
		if err := os.WriteFile(secret, []byte(u.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) error {
		return Run(t.Context(), "filecloud-server", args, strings.NewReader("example-password\n"), io.Discard, io.Discard, BuildInfo{})
	}
	requireSuccess := func(args ...string) {
		t.Helper()
		if err := run(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}

	useNewDatabase()
	dataDir := t.TempDir()
	const noTLS = "--postgres-no-tls"
	if err := run("init", "--data-dir", dataDir, "--metadata-backend", "postgres"); err == nil {
		t.Fatal("init accepted TCP without TLS by default")
	}
	requireSuccess("init", "--data-dir", dataDir, "--metadata-backend", "postgres", noTLS)
	requireSuccess("user", "add", "--data-dir", dataDir, "--username", "alice", "--password-stdin", noTLS)
	requireSuccess("user", "reset-password", "--data-dir", dataDir, "--username", "alice", "--password-stdin", noTLS)
	requireSuccess("user", "reset-totp", "--data-dir", dataDir, "--username", "alice", noTLS)
	requireSuccess("gc", "--data-dir", dataDir, "--dry-run", noTLS)
	requireSuccess("integrity", "check", "--data-dir", dataDir, noTLS)
	if err := run("integrity", "check", "--data-dir", dataDir); err == nil {
		t.Fatal("the no-TLS choice affected a later invocation without the flag")
	}
	if err := run("integrity", "check", "--data-dir", dataDir, noTLS+"=false"); err == nil {
		t.Fatal("--postgres-no-tls=false disabled TLS")
	}
	config := writeCLIConfig(t, map[string]any{"defaults": map[string]any{
		"data-dir": dataDir, "postgres-no-tls": true, "FILECLOUD_POSTGRES_DSN_FILE": secret,
	}})
	requireSuccess("integrity", "check", "--config", config)
	if err := run("integrity", "check", "--config", config, noTLS+"=false"); err == nil {
		t.Fatal("--postgres-no-tls=false did not override the JSON option")
	}

	t.Run("serve", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		r, w := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := Run(ctx, "filecloud-server", []string{"serve", "--data-dir", dataDir, "--listen", "127.0.0.1:0", "--gc-at", "off", noTLS}, nil, w, io.Discard, BuildInfo{})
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
		line, err := bufio.NewReader(r).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		addr, ok := strings.CutPrefix(strings.TrimSpace(line), "listening on ")
		if !ok {
			t.Fatalf("unexpected serve output: %q", line)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("readiness status = %d", resp.StatusCode)
		}
	})

	useNewDatabase()
	sqliteDir := t.TempDir()
	requireSuccess("init", "--data-dir", sqliteDir)
	requireSuccess("metadata", "migrate", "--data-dir", sqliteDir, "--to", "postgres", "--dry-run", noTLS)
	requireSuccess("metadata", "migrate", "--data-dir", sqliteDir, "--to", "postgres", noTLS)
	requireSuccess("integrity", "check", "--data-dir", sqliteDir, noTLS)
}
