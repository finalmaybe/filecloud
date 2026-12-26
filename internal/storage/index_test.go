package storage

import (
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestIndexEntriesAndCategories(t *testing.T) {
	s := openAccountStore(t)
	defer closeAccountStore(t, s)
	ctx := t.Context()
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	const newer, older = "2026-12-25T00:00:00Z", "2026-12-24T00:00:00Z"
	createIndexTestUser(t, s, "owner", now)
	createIndexTestUser(t, s, "other", now)
	createIndexTestLibrary(t, s, "owner", "A", now)
	createIndexTestLibrary(t, s, "owner", "B", now)
	createIndexTestLibrary(t, s, "other", "A", now)
	applyIndexTestItems(t, s, "owner", "A", now, []IndexItem{
		{Path: "目录", ModifiedAt: newer, Kind: "directory", Size: 1000},
		{Path: "目录/É%_Photo.jpg", ModifiedAt: newer, Kind: "photo", Size: 40},
		{Path: "Other.jpg", ModifiedAt: newer, Kind: "photo", Size: 40},
		{Path: "graphic.svg", ModifiedAt: newer, Kind: "image", Size: 11},
		{Path: "clip.mp4", ModifiedAt: older, Kind: "video", Size: 5_000_000_000},
		{Path: "song.mp3", ModifiedAt: older, Kind: "audio", Size: 12},
		{Path: "manual.pdf", ModifiedAt: older, Kind: "pdf", Size: 1},
		{Path: "file.doc", ModifiedAt: older, Kind: "document", Size: 2},
		{Path: "table.xls", ModifiedAt: older, Kind: "spreadsheet", Size: 3},
		{Path: "slides.ppt", ModifiedAt: older, Kind: "presentation", Size: 4},
		{Path: "notes.txt", ModifiedAt: older, Kind: "text", Size: 5},
		{Path: "backup.zip", ModifiedAt: older, Kind: "archive", Size: 6},
		{Path: "code.go", ModifiedAt: older, Kind: "code", Size: 7},
		{Path: "zero.bin", ModifiedAt: older, Kind: "other"},
		{Path: "empty.bin", ModifiedAt: older, Kind: "other"},
	})
	applyIndexTestItems(t, s, "owner", "B", now, []IndexItem{{Path: "Tie.jpg", ModifiedAt: newer, Kind: "photo", Size: 40}})
	applyIndexTestItems(t, s, "other", "A", now, []IndexItem{{Path: "Private.jpg", ModifiedAt: newer, Kind: "photo", Size: 8_000_000_000}})
	gen, ready, err := s.IndexGeneration(ctx, "owner", "")
	if err != nil || !ready {
		t.Fatalf("complete generation = %d ready=%t err=%v", gen, ready, err)
	}
	q := IndexQuery{Owner: "owner", Generation: gen, Now: now, Limit: 100}
	for _, tc := range []struct {
		name, mode, lib, term, kind, since string
		want                               []string
	}{
		{name: "album order with ties", mode: "photos", want: []string{"B/Tie.jpg", "A/目录/É%_Photo.jpg", "A/Other.jpg"}},
		{name: "image includes album formats", mode: "search", kind: "image", want: []string{"B/Tie.jpg", "A/目录/É%_Photo.jpg", "A/graphic.svg", "A/Other.jpg"}},
		{name: "literal normalized basename", mode: "search", term: "é%_photo", want: []string{"A/目录/É%_Photo.jpg"}},
		{name: "does not match ancestor name", mode: "search", term: "目录", want: []string{"A/目录"}},
		{name: "inclusive lower bound and files only", mode: "search", lib: "A", kind: "file", since: newer, want: []string{"A/目录/É%_Photo.jpg", "A/graphic.svg", "A/Other.jpg"}},
		{name: "all includes directories", mode: "search", kind: "all", since: newer, want: []string{"B/Tie.jpg", "A/目录/É%_Photo.jpg", "A/目录", "A/graphic.svg", "A/Other.jpg"}},
		{name: "exact kind", mode: "search", kind: "pdf", want: []string{"A/manual.pdf"}},
		{name: "largest is size first", mode: "largest", want: []string{"A/clip.mp4", "B/Tie.jpg", "A/目录/É%_Photo.jpg", "A/Other.jpg", "A/song.mp3", "A/graphic.svg", "A/code.go", "A/backup.zip", "A/notes.txt", "A/slides.ppt", "A/table.xls", "A/file.doc", "A/manual.pdf", "A/zero.bin", "A/empty.bin"}},
		{name: "largest intersects filters", mode: "largest", lib: "A", kind: "image", term: ".jpg", since: newer, want: []string{"A/目录/É%_Photo.jpg", "A/Other.jpg"}},
		{name: "largest never returns directories", mode: "largest", kind: "directory"},
		{name: "album never returns other images", mode: "photos", term: ".svg", kind: "image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := q
			query.Mode, query.Library, query.Term, query.Kind, query.Since = tc.mode, tc.lib, tc.term, tc.kind, tc.since
			rows := readIndexTestEntries(t, s, query, tc.want)
			for _, entry := range rows {
				if entry.CommitID != "head" || entry.LibraryName != "Library "+entry.LibraryID {
					t.Fatalf("missing Head or library metadata in %+v", entry)
				}
			}
			// Seek one item at a time, including an exclusive zero-sized cursor.
			query.Limit = 1
			for i, want := range tc.want {
				entry := readIndexTestEntries(t, s, query, []string{want})[0]
				if entry != rows[i] {
					t.Fatalf("paged entry = %+v, want %+v", entry, rows[i])
				}
				query.After = IndexCursor{Modified: entry.ModifiedAt, Size: entry.Size, Library: entry.LibraryID, Path: entry.Path}
			}
			readIndexTestEntries(t, s, query, nil)
		})
	}
	readIndexTestCategories(t, s, q, map[string]int64{"video": 5_000_000_000, "image": 131, "audio": 12, "document": 15, "other": 13})
	q.Owner = "other"
	readIndexTestCategories(t, s, q, map[string]int64{"video": 0, "image": 8_000_000_000, "audio": 0, "document": 0, "other": 0})
	q.Generation = 0
	readIndexTestCategories(t, s, q, map[string]int64{"video": 0, "image": 0, "audio": 0, "document": 0, "other": 0})
}

func TestApplyIndexChangesPinsGenerationsAndFiltersLiveVisibility(t *testing.T) {
	s := openAccountStore(t)
	defer closeAccountStore(t, s)
	ctx := t.Context()
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	modified := formatTime(now)
	createIndexTestUser(t, s, "owner", now)
	library := createIndexTestLibrary(t, s, "owner", "A", now)
	requireIndexTestWake(t, s, "publication")
	applyIndexTestItems(t, s, "owner", "A", now, []IndexItem{
		{Path: "D%_", ModifiedAt: modified, Kind: "directory"},
		{Path: "D%_/old.jpg", ModifiedAt: modified, Kind: "photo", Size: 2},
		{Path: "D%_/nested", ModifiedAt: modified, Kind: "directory"},
		{Path: "D%_0.bin", ModifiedAt: modified, Kind: "other", Size: 3},
		{Path: "resize.txt", ModifiedAt: modified, Kind: "text", Size: 10},
	})
	gen, ready, err := s.IndexGeneration(ctx, "owner", "A")
	if err != nil || !ready || gen != now.UnixMicro() {
		t.Fatalf("complete generation = %d ready=%t err=%v", gen, ready, err)
	}
	library, err = s.UpdateLibraryHead(ctx, "owner", "A", library.HeadCommitID, library.HeadVersion, "next", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	requireIndexTestWake(t, s, "publication")
	if got, ready, err := s.IndexGeneration(ctx, "owner", "A"); err != nil || ready || got != gen {
		t.Fatalf("pending generation = %d ready=%t err=%v", got, ready, err)
	}
	requireIndexTestWake(t, s, "pending generation")
	job := IndexJob{Owner: "owner", Library: "A", Head: "next", Previous: "head", Root: "root"}
	if jobs, err := s.IndexJobs(ctx); err != nil || !slices.Equal(jobs, []IndexJob{job}) {
		t.Fatalf("pending jobs = %+v, %v; want %+v", jobs, err, job)
	}
	changes := IndexChange{
		Removed: []string{"resize.txt"}, RemovedFolders: []string{"D%_"},
		Added: []IndexItem{{Path: "D%_/new.jpg", ModifiedAt: modified, Kind: "photo", Size: 7}, {Path: "resize.txt", ModifiedAt: modified, Kind: "text", Size: 20}},
	}
	if err := s.ApplyIndexChanges(ctx, job, "next-root", changes, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyIndexChanges(ctx, job, "next-root", changes, now); !errors.Is(err, ErrHeadConflict) {
		t.Fatalf("stale job error = %v, want ErrHeadConflict", err)
	}
	nextGen, ready, err := s.IndexGeneration(ctx, "owner", "")
	if err != nil || !ready || nextGen != gen+1 {
		t.Fatalf("next generation = %d ready=%t err=%v", nextGen, ready, err)
	}
	old := IndexQuery{Owner: "owner", Mode: "search", Generation: gen, Now: now, Limit: 10}
	current := old
	current.Generation = nextGen
	oldRows := readIndexTestEntries(t, s, old, []string{"A/resize.txt", "A/D%_0.bin", "A/D%_/old.jpg", "A/D%_/nested", "A/D%_"})
	newRows := readIndexTestEntries(t, s, current, []string{"A/resize.txt", "A/D%_0.bin", "A/D%_/new.jpg", "A/D%_"})
	if oldRows[0].Size != 10 || oldRows[1].CommitID != "head" || newRows[0].Size != 20 || newRows[1].CommitID != "next" {
		t.Fatalf("pinned old rows = %+v; current rows = %+v", oldRows, newRows)
	}
	readIndexTestCategories(t, s, old, map[string]int64{"video": 0, "image": 2, "audio": 0, "document": 10, "other": 3})
	readIndexTestCategories(t, s, current, map[string]int64{"video": 0, "image": 7, "audio": 0, "document": 20, "other": 3})
	old.Now = now.Add(24 * time.Hour) // HistoryDays=1, even before GC marks it pruned.
	readIndexTestEntries(t, s, old, nil)
	zeros := map[string]int64{"video": 0, "image": 0, "audio": 0, "document": 0, "other": 0}
	readIndexTestCategories(t, s, old, zeros)
	if err := s.TrashLibrary(ctx, "owner", "A", library.Name, library.HeadVersion, now); err != nil {
		t.Fatal(err)
	}
	readIndexTestEntries(t, s, current, nil)
	readIndexTestCategories(t, s, current, zeros)
	if err := s.RestoreLibrary(ctx, "owner", "A", now); err != nil {
		t.Fatal(err)
	}
	requireIndexTestWake(t, s, "library restore")
	if err := s.PruneIndex(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	old.Now = now
	readIndexTestEntries(t, s, old, nil)
	readIndexTestEntries(t, s, current, []string{"A/resize.txt", "A/D%_0.bin", "A/D%_/new.jpg", "A/D%_"})
}

func TestIndexMigrationFromPhotoIndex(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			var db *sql.DB
			var apply func(legacy bool) error
			legacyVersion, nextVersion := 17, 18
			switch backend {
			case "SQLite":
				var err error
				db, err = openDB(filepath.Join(t.TempDir(), _databaseName))
				if err != nil {
					t.Fatal(err)
				}
				defer closeDB(t, db)
				migrations := metadataMigrations()
				apply = func(legacy bool) error {
					if legacy {
						return migrate(ctx, db, migrations[:legacyVersion])
					}
					return migrate(ctx, db, migrations)
				}
			case "PostgreSQL":
				db = openPostgresSchemaTestDB(t)
				legacyVersion, nextVersion = 4, 5
				migrations := postgresMigrations()
				apply = func(legacy bool) error {
					if legacy {
						return migratePostgresSchema(ctx, db, "store", true, true, migrations[:legacyVersion])
					}
					return postgresSchema(ctx, db, "store", false, true)
				}
			}
			if err := apply(true); err != nil {
				t.Fatal(err)
			}
			if backend == "PostgreSQL" {
				postgresSchemaTestExec(t, db, `SET search_path = filecloud, pg_temp`)
			}
			s := &Store{db: db, indexWake: make(chan struct{}, 1)}
			now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
			createIndexTestUser(t, s, "owner", now)
			createIndexTestLibrary(t, s, "owner", "A", now)
			postgresSchemaTestExec(t, db, `UPDATE schema_migrations SET applied_at='original' WHERE version=$1`, legacyVersion)
			postgresSchemaTestExec(t, db, `UPDATE users SET photo_generation=$1 WHERE id='owner'`, now.UnixMicro())
			postgresSchemaTestExec(t, db, `INSERT INTO photo_heads VALUES ('owner','A',$1,0,'head','old-root')`, now.UnixMicro())
			postgresSchemaTestExec(t, db, `INSERT INTO photo_items VALUES ('owner','A','old.jpg',$1,0,$2,'old.jpg')`, now.UnixMicro(), formatTime(now))
			for range 2 { // The second startup must not recreate the old index or rewrite history.
				if err := apply(false); err != nil {
					t.Fatal(err)
				}
			}
			if got := postgresSchemaTestScalar[int](t, db, `SELECT MAX(version) FROM schema_migrations`); got != nextVersion {
				t.Fatalf("migration version = %d, want %d", got, nextVersion)
			}
			if got := postgresSchemaTestScalar[string](t, db, `SELECT applied_at FROM schema_migrations WHERE version=$1`, legacyVersion); got != "original" {
				t.Fatalf("old migration history was replaced: %q", got)
			}
			if backend == "PostgreSQL" {
				if !postgresSchemaTestScalar[bool](t, db, `SELECT to_regclass('photo_heads') IS NULL AND to_regclass('photo_items') IS NULL`) {
					t.Fatal("PG kept old photo tables")
				}
			} else if got := postgresSchemaTestScalar[int](t, db, `SELECT COUNT(*) FROM sqlite_schema WHERE type='table' AND name IN ('photo_heads','photo_items')`); got != 0 {
				t.Fatal("SQLite kept old photo tables")
			}
			if lib, err := s.GetLibrary(ctx, "owner", "A"); err != nil || lib.Name != "Library A" || lib.HeadVersion != 1 || lib.HeadCommitID == nil || *lib.HeadCommitID != "head" {
				t.Fatalf("authoritative library metadata changed: %+v, %v", lib, err)
			}
			if ok, err := s.IsCommitPublished(ctx, "owner", "A", "head"); err != nil || !ok {
				t.Fatalf("published commit changed: %t, %v", ok, err)
			}
			if generation, ready, err := s.IndexGeneration(ctx, "owner", ""); err != nil || ready || generation != now.UnixMicro() {
				t.Fatalf("migrated generation = %d, ready=%t, err=%v", generation, ready, err)
			}
			applyIndexTestItems(t, s, "owner", "A", now, []IndexItem{{Path: "new.jpg", ModifiedAt: formatTime(now), Kind: "photo", Size: 10}})
			generation, ready, err := s.IndexGeneration(ctx, "owner", "")
			if err != nil || !ready || generation != now.UnixMicro()+1 {
				t.Fatalf("rebuilt generation = %d, ready=%t, err=%v", generation, ready, err)
			}
			readIndexTestEntries(t, s, IndexQuery{Owner: "owner", Mode: "photos", Generation: generation, Now: now, Limit: 2}, []string{"A/new.jpg"})
		})
	}
}

func createIndexTestUser(t *testing.T, s *Store, owner string, now time.Time) {
	t.Helper()
	if err := s.CreateUser(t.Context(), User{ID: owner, Username: owner, PasswordHash: "hash"}, now); err != nil {
		t.Fatal(err)
	}
}

func createIndexTestLibrary(t *testing.T, s *Store, owner, id string, now time.Time) Library {
	t.Helper()
	ctx := t.Context()
	if _, _, err := s.CreateLibrary(ctx, Library{ID: id, OwnerUserID: owner, Name: "Library " + id, HistoryDays: 1}, now); err != nil {
		t.Fatal(err)
	}
	lib, err := s.UpdateLibraryHead(ctx, owner, id, nil, 0, "head", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func applyIndexTestItems(t *testing.T, s *Store, owner, lib string, now time.Time, items []IndexItem) {
	t.Helper()
	ctx := t.Context()
	jobs, err := s.IndexJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if job.Owner == owner && job.Library == lib {
			if job.Previous != "" || job.Root != "" || job.Head != "head" {
				t.Fatalf("unexpected backfill job: %+v", job)
			}
			if err := s.ApplyIndexChanges(ctx, job, "root", IndexChange{Added: items}, now); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("expected backfill job for %s/%s, got %+v", owner, lib, jobs)
}

func requireIndexTestWake(t *testing.T, s *Store, source string) {
	t.Helper()
	select {
	case <-s.IndexChanges():
	default:
		t.Fatalf("%s did not wake indexer", source)
	}
}

func readIndexTestEntries(t *testing.T, s *Store, q IndexQuery, want []string) []IndexEntry {
	t.Helper()
	rows, err := s.IndexEntries(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(rows))
	for _, row := range rows {
		paths = append(paths, row.LibraryID+"/"+row.Path)
	}
	if !slices.Equal(paths, want) {
		t.Fatalf("IndexEntries(%+v) = %q, want %q", q, paths, want)
	}
	return rows
}

func readIndexTestCategories(t *testing.T, s *Store, q IndexQuery, want map[string]int64) {
	t.Helper()
	if got, err := s.IndexCategories(t.Context(), q.Owner, q.Generation, q.Now); err != nil || !maps.Equal(got, want) {
		t.Fatalf("IndexCategories(%+v) = %v, %v; want %v", q, got, err, want)
	}
}
