package serverapp

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/testutil/pgtest"
)

func TestMetadataMigrateCommandRoutingAndRedaction(t *testing.T) {
	const usage = "usage: filecloud-server metadata migrate --data-dir PATH --to postgres [--dry-run] [--postgres-no-tls]"
	for _, args := range [][]string{
		{"metadata"},
		{"metadata", "other"},
		{"metadata", "migrate", "--data-dir", "x"},
		{"metadata", "migrate", "--data-dir", "x", "--to", "sqlite"},
		{"metadata", "migrate", "--data-dir", "x", "--to", "password-canary"},
		{"metadata", "migrate", "--data-dir", "x", "--to", "postgres", "--dry-run=password-canary"},
		{"metadata", "migrate", "--data-dir", "x", "--to", "postgres", "--postgres-no-tls=password-canary"},
		{"metadata", "migrate", "--data-dir", "x", "--to", "postgres", "extra"},
	} {
		var logs bytes.Buffer
		err := Run(t.Context(), "filecloud-server", args, nil, io.Discard, &logs, BuildInfo{})
		if err == nil || err.Error() != usage || strings.Contains(logs.String(), "canary") {
			t.Fatalf("metadata error = %v, logs = %q", err, logs.String())
		}
	}
	var output bytes.Buffer
	if err := Run(t.Context(), "filecloud-server", []string{"metadata", "migrate", "--help"}, nil, &output, io.Discard, BuildInfo{}); err != nil || strings.TrimSpace(output.String()) != usage {
		t.Fatalf("metadata help = %q, %v", output.String(), err)
	}
	if err := Run(t.Context(), "filecloud-client", []string{"metadata", "migrate"}, nil, io.Discard, io.Discard, BuildInfo{}); err == nil || !strings.Contains(err.Error(), "only available in filecloud-server") {
		t.Fatalf("client metadata command = %v", err)
	}
}

func TestPostgresMetadataMigrateCommand(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(secret, []byte(pgtest.NewDatabase(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FILECLOUD_POSTGRES_DSN_FILE", secret)
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := Run(t.Context(), "filecloud-server", []string{"init", "--data-dir", dataDir}, nil, io.Discard, io.Discard, BuildInfo{}); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), "filecloud-server", []string{"user", "add", "--data-dir", dataDir, "--username", "alice", "--password-stdin"}, strings.NewReader("password-canary\n"), io.Discard, io.Discard, BuildInfo{}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(dataDir))
	for _, dryRun := range []bool{true, false} {
		args := []string{"metadata", "migrate", "--data-dir", filepath.Base(dataDir), "--to", "postgres"}
		wantBackend := "postgres"
		if dryRun {
			args = append(args, "--dry-run")
			wantBackend = "sqlite"
		}
		var output, logs bytes.Buffer
		if err := Run(t.Context(), "filecloud-server", args, nil, &output, &logs, BuildInfo{}); err != nil {
			t.Fatal(err)
		}
		var report metadataMigrateReport
		if err := json.Unmarshal(output.Bytes(), &report); err != nil || report.DryRun != dryRun || report.From != "sqlite" || report.To != "postgres" || report.Backend != wantBackend || report.Tables["users"] != 1 {
			t.Fatalf("metadata report = %q, error = %v", output.String(), err)
		}
		for _, value := range []string{"alice", "password-canary", secret} {
			if strings.Contains(output.String()+logs.String(), value) {
				t.Fatalf("output exposed migration data: %q / %q", output.String(), logs.String())
			}
		}
	}
	var output bytes.Buffer
	if err := Run(t.Context(), "filecloud-server", []string{"integrity", "check", "--data-dir", dataDir}, nil, &output, io.Discard, BuildInfo{}); err != nil || !strings.Contains(output.String(), "issues=0") {
		t.Fatalf("integrity after migration = %q, %v", output.String(), err)
	}
}
