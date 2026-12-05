package clientapp

import "testing"

func TestIndexRefreshWritesOnlyChangedPaths(t *testing.T) {
	ctx := t.Context()
	db, err := initializeClientDB(ctx, t.TempDir(), syncDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	paths := []checkoutPath{{path: "notes", kind: "File", id: "object", mtime: "now", size: 10}, {path: "other", kind: "File", id: "unchanged", mtime: "then", size: 2}}
	changes := func() int64 {
		t.Helper()
		var n int64
		if err := db.QueryRow(`SELECT total_changes()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	refresh := func() {
		t.Helper()
		if err := replacePathIndex(ctx, db, "tree", paths); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	before := changes()
	refresh()
	if n := changes() - before; n != 0 {
		t.Fatalf("unchanged refresh wrote %d rows", n)
	}
	paths[0].unmaterialized = true
	refresh()
	var actual string
	if err := db.QueryRow(`SELECT actual_mtime FROM path_index WHERE path='notes'`).Scan(&actual); err != nil || actual != "" {
		t.Fatalf("lost materialization change: %q, %v", actual, err)
	}
}
