package cliconfig

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	return writeConfigFile(t, "configuration-canary.json", contents)
}

func writeConfigFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFlagSetParseConfigPrecedenceAndVisit(t *testing.T) {
	for _, tc := range []struct{ file, contents string }{
		{"config.json", `{
			"defaults": {"count": 11, "enabled": true, "web-admin-user": ["old"], "other-command-flag": 42},
			"commands": {
				"integrity check": {"count": 9007199254740993, "timeout": "2m30s", "web-admin-user": ["alice", "bob"], "FILECLOUD_POSTGRES_DSN_FILE": ""},
				"init": {"unknown": null}
			}
		}`},
		{"config.yaml", `
defaults:
  count: 11
  enabled: true
  web-admin-user: [old]
  other-command-flag: 42
commands:
  "integrity check":
    count: 9007199254740993
    timeout: "2m30s"
    web-admin-user: [alice, bob]
    FILECLOUD_POSTGRES_DSN_FILE: ""
  init:
    unknown: null
`},
		{"config.toml", `
[defaults]
count = 11
enabled = true
web-admin-user = ["old"]
other-command-flag = 42

[commands."integrity check"]
count = 9_007_199_254_740_993
timeout = "2m30s"
web-admin-user = ["alice", "bob"]
FILECLOUD_POSTGRES_DSN_FILE = ""

[commands.init]
unknown = true
`},
	} {
		t.Run(tc.file, func(t *testing.T) {
			checkConfigPrecedenceAndVisit(t, writeConfigFile(t, tc.file, tc.contents))
		})
	}
}

func checkConfigPrecedenceAndVisit(t *testing.T, config string) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		args    []string
		admins  []string
		enabled bool
	}{
		{"config only", nil, []string{"alice", "bob"}, true},
		{"command line replaces whole group", []string{"--web-admin-user", "carol", "--enabled=false", "--web-admin-user=dave"}, []string{"carol", "dave"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := NewFlagSet("integrity check", io.Discard)
			var admins []string
			flags.Repeatable("web-admin-user", "", func(value string) error { admins = append(admins, value); return nil })
			enabled := flags.Bool("enabled", false, "")
			count := flags.Int64("count", 1, "")
			timeout := flags.Duration("timeout", time.Second, "")
			untouched := flags.String("untouched", "default", "")
			var dsnFile *string
			flags.EnvPath("FILECLOUD_POSTGRES_DSN_FILE", &dsnFile)
			if err := flags.Parse(append([]string{"--config", config}, tc.args...)); err != nil {
				t.Fatal(err)
			}
			if *enabled != tc.enabled || *count != 9007199254740993 || *timeout != 150*time.Second || *untouched != "default" || !slices.Equal(admins, tc.admins) || dsnFile == nil || *dsnFile != "" {
				t.Fatalf("unexpected parsed values: enabled=%t count=%d timeout=%v untouched=%q admins=%v dsn configured=%t", *enabled, *count, *timeout, *untouched, admins, dsnFile != nil)
			}
			var visited []string
			flags.Visit(func(option *flag.Flag) { visited = append(visited, option.Name) })
			if !slices.Equal(visited, []string{"config", "count", "enabled", "timeout", "web-admin-user"}) {
				t.Fatalf("Visit = %v", visited)
			}
		})
	}
}

func TestFlagSetParseConfigEmptyListAndExplicitValue(t *testing.T) {
	for _, tc := range []struct{ file, contents string }{
		{"config.json", `{"defaults":{"web-admin-user":["alice"],"timeout":"canary"},"commands":{"serve":{"web-admin-user":[]}}}`},
		{"config.yaml", "defaults: {web-admin-user: [alice], timeout: canary}\ncommands: {serve: {web-admin-user: []}}"},
		{"config.toml", "[defaults]\nweb-admin-user = [\"alice\"]\ntimeout = \"canary\"\n[commands.serve]\nweb-admin-user = []"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			config := writeConfigFile(t, tc.file, tc.contents)
			flags := NewFlagSet("serve", io.Discard)
			flags.Repeatable("web-admin-user", "", func(string) error { t.Error("empty array must replace the default list"); return nil })
			timeout := flags.Duration("timeout", time.Second, "")
			if err := flags.Parse([]string{"--timeout", "10s", "--config=" + config}); err != nil || *timeout != 10*time.Second {
				t.Fatalf("explicit timeout = %v, %v", *timeout, err)
			}
		})
	}
}

func TestFlagSetParseConfigErrorsDoNotExposeValues(t *testing.T) {
	for _, tc := range []struct{ name, contents, want string }{
		{"syntax", `{"canary" : invalid}`, "expected a JSON object"},
		{"trailing JSON", `{} "canary"`, "expected a JSON object"},
		{"top level", `{"canary":"private-content"}`, "top level"},
		{"section type", `{"commands":{"serve":null}}`, "map command names"},
		{"duplicate command masks bad type", `{"commands":{"serve":"canary","serve":{}}}`, "map command names"},
		{"unknown key", `{"commands":{"serve":{"canary":"private-content"}}}`, "unsupported key"},
		{"malformed duration", `{"defaults":{"timeout":"canary"}}`, "invalid value for timeout"},
		{"repeat requires strings", `{"defaults":{"web-admin-user":["canary",null]}}`, "invalid value for web-admin-user"},
		{"file path must be a string", `{"defaults":{"FILECLOUD_POSTGRES_DSN_FILE":{"canary":true}}}`, "invalid value for FILECLOUD_POSTGRES_DSN_FILE"},
		{"no arbitrary env", `{"commands":{"serve":{"FILECLOUD_CANARY":"private-content"}}}`, "unsupported key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var diagnostics bytes.Buffer
			flags := NewFlagSet("serve", &diagnostics)
			flags.Duration("timeout", time.Second, "")
			flags.Repeatable("web-admin-user", "", func(string) error { return nil })
			var dsnFile *string
			flags.EnvPath("FILECLOUD_POSTGRES_DSN_FILE", &dsnFile)
			err := flags.Parse([]string{"--config", writeConfig(t, tc.contents)})
			if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.want) || strings.Contains(strings.ToLower(err.Error()+diagnostics.String()), "canary") || strings.Contains(err.Error()+diagnostics.String(), "private-content") {
				t.Fatalf("error = %v, diagnostics = %q; want redacted %q", err, diagnostics.String(), tc.want)
			}
		})
	}
}

func TestFlagSetParseConfigFormatByExtension(t *testing.T) {
	const yaml = "defaults:\n  count: 11\n"
	const toml = "[defaults]\ncount = 11\n"
	const json = `{"defaults":{"count":11}}`
	const unsupported = "supported suffix (.yaml, .yml, .toml, .json; case-insensitive)"
	for _, tc := range []struct{ name, contents, wantError string }{
		{"config.yaml", yaml, ""},
		{"config.YmL", yaml, ""},
		{"config.YAML", yaml, ""},
		{"config.backup.ToMl", toml, ""},
		{"config.JsOn", json, ""},
		{"config", yaml, unsupported},
		{"config.conf", yaml, unsupported},
		{"config.json.backup", json, unsupported},
		{"yaml-in-config.JsOn", yaml, "expected a JSON object"},
		{"yaml-in-config.toml", yaml, "expected a TOML object"},
		{"toml-in-config.yaml", toml, "expected a YAML object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := NewFlagSet("serve", io.Discard)
			count := flags.Int("count", 0, "")
			err := flags.Parse([]string{"--config", writeConfigFile(t, tc.name, tc.contents)})
			if tc.wantError != "" {
				if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("Parse error = %v; want %q", err, tc.wantError)
				}
				return
			}
			if err != nil || *count != 11 {
				t.Fatalf("count = %d, Parse error = %v; want 11", *count, err)
			}
		})
	}
}

func TestFlagSetParseConfigChecksSuffixBeforeFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "configs.yaml")
	for _, tc := range []struct{ name, wantError string }{
		{"config", "supported suffix (.yaml, .yml, .toml, .json; case-insensitive)"},
		{"config.conf", "supported suffix (.yaml, .yml, .toml, .json; case-insensitive)"},
		{"config.yaml", "readable regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := NewFlagSet("serve", io.Discard)
			err := flags.Parse([]string{"--config", filepath.Join(dir, tc.name)})
			if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Parse error = %v; want %q", err, tc.wantError)
			}
		})
	}
}

func TestFlagSetParseConfigYAMLAndTOMLValidation(t *testing.T) {
	for _, tc := range []struct{ name, file, contents, want string }{
		{"YAML second document", "config.yaml", "{}\n---\ncanary: value", "expected a YAML object"},
		{"YAML duplicate key", "config.yaml", "defaults: {canary: alice, canary: bob}", "expected a YAML object"},
		{"YAML non-string key", "config.yaml", "defaults: {42: canary}", "defaults must be an object"},
		{"YAML null command", "config.yaml", "commands: {canary: null}", "commands must map command names to objects"},
		{"YAML null path", "config.yaml", "defaults: {FILECLOUD_SYNC_SELECTION_FILE: null}", "invalid value for FILECLOUD_SYNC_SELECTION_FILE"},
		{"YAML null in array", "config.yaml", "defaults: {user: [canary, null]}", "invalid value for user"},
		{"YAML integral float", "config.yaml", "defaults: {count: 10.0}", "invalid value for count"},
		{"YAML overflow", "config.yaml", "defaults: {count: 9223372036854775808}", "invalid value for count"},
		{"TOML malformed", "config.toml", "[canary", "expected a TOML object"},
		{"TOML duplicate key", "config.toml", "[defaults]\ncanary = 1\ncanary = 2", "expected a TOML object"},
		{"TOML command type", "config.toml", "[commands]\ncanary = []", "commands must map command names to objects"},
		{"TOML unknown key", "config.toml", "[commands.serve]\ncanary = true", "unsupported key"},
		{"TOML mixed array", "config.toml", `defaults = {user = ["canary", 1]}`, "invalid value for user"},
		{"TOML integral float", "config.toml", "[defaults]\ncount = 10.0", "invalid value for count"},
		{"TOML date as path", "config.toml", "[defaults]\nFILECLOUD_SYNC_SELECTION_FILE = 2025-01-01", "invalid value for FILECLOUD_SYNC_SELECTION_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var diagnostics bytes.Buffer
			flags := NewFlagSet("serve", &diagnostics)
			flags.Int64("count", 0, "")
			flags.Repeatable("user", "", func(string) error { t.Error("invalid config set a user"); return nil })
			var path *string
			flags.EnvPath("FILECLOUD_SYNC_SELECTION_FILE", &path)
			err := flags.Parse([]string{"--config", writeConfigFile(t, tc.file, tc.contents)})
			if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error()+diagnostics.String(), "canary") {
				t.Fatalf("error = %v, diagnostics = %q; want redacted %q", err, diagnostics.String(), tc.want)
			}
		})
	}
}

func TestFlagSetParseConfigFileSizeLimit(t *testing.T) {
	const prefix = "defaults: {count: 11}\n# "
	for _, size := range []int{1 << 20, 1<<20 + 1} {
		flags := NewFlagSet("serve", io.Discard)
		count := flags.Int("count", 0, "")
		config := writeConfigFile(t, "config.yaml", prefix+strings.Repeat("x", size-len(prefix)))
		err := flags.Parse([]string{"--config", config})
		if size == 1<<20 {
			if err != nil || *count != 11 {
				t.Fatalf("config of size %d: count = %d, error = %v", size, *count, err)
			}
		} else if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "exceeds 1 MiB") {
			t.Fatalf("config of size %d: error = %v; want size limit error", size, err)
		}
	}
}

func TestFlagSetParseConfigArgumentIsNotScannedInAFlagValue(t *testing.T) {
	flags := NewFlagSet("serve", io.Discard)
	value := flags.String("value", "", "")
	if err := flags.Parse([]string{"--value", "--config"}); err != nil || *value != "--config" {
		t.Fatalf("value = %q, error = %v", *value, err)
	}
}
