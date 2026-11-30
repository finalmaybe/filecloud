package syncignore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSelectionInheritsNearestPath(t *testing.T) {
	selection := Selection{Default: true, Paths: map[string]bool{
		"work": false, "work/current/report.txt": true, "work/shared": true, "work/shared/private": false,
	}}
	for path, want := range map[string]bool{
		"": true, "work": false, "work/current": false, "work/current/report.txt": true,
		"work/current/other.txt": false, "work/shared/notes": true, "work/shared/private/notes": false,
		"workshop/report.txt": true,
	} {
		if got := selection.Selected(path); got != want {
			t.Errorf("Selected(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestSelectionValidateProtocolRelativePaths(t *testing.T) {
	if err := (Selection{Paths: map[string]bool{"工作/报告 1.txt": true, "docs/.private": false}}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", ".", "..", "./docs", "docs/../a", "docs//a", "docs/", "/docs", `C:\docs`, `docs\a`, "docs/\x00", "a/e\u0301"} {
		t.Run(path, func(t *testing.T) {
			if err := (Selection{Paths: map[string]bool{path: false}}).Validate(); err == nil {
				t.Fatal("invalid path accepted")
			}
		})
	}
}

func TestLoadSelectionIndependentOfGlobalRules(t *testing.T) {
	file := filepath.Join(t.TempDir(), "rules.json")
	for _, path := range []string{"", file} {
		got, err := LoadSelection(path)
		if err != nil || !got.Default || len(got.Paths) != 0 {
			t.Fatalf("LoadSelection(%q) = %+v, %v", path, got, err)
		}
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"Default":false,"Paths":{"docs/file":true}}`)
	selection, err := LoadSelection(file)
	if err != nil || selection.Default || !selection.Paths["docs/file"] {
		t.Fatalf("LoadSelection = %+v, %v", selection, err)
	}
	write(`{"Patterns":["*.tmp"],"Selection":{"Default":false}}`)
	global, err := Load(file)
	if err != nil || global.Selection != nil || !global.Match("test.tmp") {
		t.Fatalf("Load global rules = %+v, %v", global, err)
	}
	for _, invalid := range []string{`null`, `[]`, `{"Paths":{"../bad":true}}`} {
		write(invalid)
		if _, err := LoadSelection(file); err == nil {
			t.Fatalf("LoadSelection accepted %s", invalid)
		}
	}
	data, err := json.Marshal(Rules{Selection: &selection})
	if err != nil {
		t.Fatal(err)
	}
	var pinned Rules
	if err := json.Unmarshal(data, &pinned); err != nil || !pinned.Active() || pinned.Selection == nil || !pinned.Selection.Selected("docs/file") {
		t.Fatalf("round-trip pinned rules = %+v, %v", pinned, err)
	}
}
