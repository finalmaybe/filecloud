package syncignore

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestNameRules(t *testing.T) {
	r := Rules{SkipHidden: true, Patterns: []string{"*.tmp", "node_modules", "image-?.png"}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		".settings": true, "photo.tmp": true, "node_modules": true, "image-一.png": true,
		"photo.tmp.txt": false, "node_modules_old": false, "image-01.png": false,
	} {
		if got := r.Match(name); got != want {
			t.Errorf("Match(%q) = %v, want %v", name, got, want)
		}
	}
	for _, invalid := range []string{"", "dir/file", `dir\file`, "foo["} {
		if err := (Rules{Patterns: []string{invalid}}).Validate(); err == nil {
			t.Errorf("accepted invalid rule %q", invalid)
		}
	}
}

func TestLoadWithoutRulesFile(t *testing.T) {
	r, err := Load("")
	if err != nil || r.Active() {
		t.Fatalf("no rules file should keep existing CLI sync behavior: rules=%+v err=%v", r, err)
	}
}

func TestLoadDesktopDefaults(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sync-ignore.json")
	want := []string{
		".DS_Store", ".ds_store", "[Tt]humbs.db", "[Dd]esktop.ini", "~$*", ".~lock.*#",
		".~*.doc", ".~*.docx", ".~*.xls", ".~*.xlsx",
		"~*.tmp", "*.crdownload", ".fuse_hidden*", ".filecloud-download-*",
	}
	r, err := Load(file)
	if err != nil || r.SkipHidden || !slices.Equal(r.Patterns, want) {
		t.Fatalf("missing Desktop rules file: rules=%+v err=%v; want patterns %q with hidden files enabled", r, err, want)
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("invalid Desktop defaults: %v", err)
	}
	for _, name := range []string{
		".DS_Store", ".ds_store", "Thumbs.db", "thumbs.db", "Desktop.ini", "desktop.ini", "~$draft.docx",
		".~lock.draft.odt#", ".~draft.doc", ".~draft.docx", ".~budget.xls", ".~budget.xlsx",
		"~WRL0001.tmp", "draft.crdownload", ".fuse_hidden123", ".filecloud-download-123",
	} {
		if !r.Match(name) {
			t.Errorf("Desktop defaults did not ignore %q", name)
		}
	}
	for _, name := range []string{
		".gitignore", "draft.tmp", "draft.part", "draft~",
		"draft.doc", "draft.docx", "budget.xls", "budget.xlsx", ".~notes.txt", ".~draft.docx.bak",
	} {
		if r.Match(name) {
			t.Errorf("Desktop defaults unexpectedly ignored %q", name)
		}
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("loading defaults should not create a rules file: %v", err)
	}
}

func TestLoadSavedRules(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sync-ignore.json")
	for _, tt := range []struct {
		name, contents string
		want           Rules
	}{
		{"custom", `{"Patterns":["scratch","*.tmp"]}`, Rules{Patterns: []string{"scratch", "*.tmp"}}},
		{"hidden only", `{"SkipHidden":true}`, Rules{SkipHidden: true}},
		{"cleared", `{"SkipHidden":false,"Patterns":[]}`, Rules{Patterns: []string{}}},
		{"empty object", `{}`, Rules{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(tt.contents), 0600); err != nil {
				t.Fatal(err)
			}
			r, err := Load(file)
			if err != nil || !reflect.DeepEqual(r, tt.want) {
				t.Fatalf("loaded rules = %#v, %v; want %#v", r, err, tt.want)
			}
		})
	}
}

func TestLoadInvalidRules(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sync-ignore.json")
	for _, invalid := range []string{"{", `{"Patterns":["dir/file"]}`} {
		if err := os.WriteFile(file, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(file); err == nil {
			t.Fatal("invalid config silently disabled rules")
		}
	}
}
