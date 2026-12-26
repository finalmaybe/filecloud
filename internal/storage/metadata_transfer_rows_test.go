package storage

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func metadataTransferSource(t *testing.T, fixture string) *sql.Tx {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), _databaseName)
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, metadataMigrations()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, fixture); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := openSQLiteDB(ctx, path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return metadataTransferTx(t, ro, &sql.TxOptions{ReadOnly: true})
}

func metadataTransferDestination(t *testing.T) *sql.DB {
	t.Helper()
	db := openPostgresSchemaTestDB(t) // Uses an isolated database from pgtest.NewDatabase.
	if err := postgresSchema(t.Context(), db, "target-store-id", true, true); err != nil {
		t.Fatal(err)
	}
	postgresSchemaTestExec(t, db, `UPDATE filecloud.schema_migrations SET applied_at = 'target-p1'`)
	return db
}

func metadataTransferTx(t *testing.T, db *sql.DB, opts *sql.TxOptions) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	return tx
}

const metadataTransferFixture = `
	INSERT INTO users (id, username, username_key, password_hash, is_admin, created_at, updated_at,
		web_language_preference, web_avatar_png, totp_secret, totp_last_step, totp_pending, totp_pending_until,
		totp_attempt_start, totp_attempt_count) VALUES
		('z-owner', CAST(X'6e00ff' AS TEXT), CAST(X'6b00fe' AS TEXT), 'pw-hash', 1, 'user-created', 'user-updated',
		 'zh', X'89504e4700ff', X'000102030405060708090a0b0c0d0e0f10111213', 5000000000,
		 X'131211100f0e0d0c0b0a09080706050403020100', 5000000001, 5000000002, 4),
		('é-owner', '', 'other-user-key', 'other-hash', 0, 'other-created', 'other-updated', 'auto', NULL, NULL, -1, NULL, 0, 0, 0);
	INSERT INTO access_tokens (id, user_id, token_hash, device_name, created_at, expires_at, revoked_at) VALUES
		(5000000000, 'z-owner', CAST('01234567890123456789012345678901' AS BLOB), CAST(X'640065' AS TEXT), 'issued', 'expiry', 'revoked'),
		(2, 'é-owner', zeroblob(32), '', 'issued-other', 'expiry-other', NULL);
	INSERT INTO libraries (id, owner_user_id, name, name_key, head_commit_id, head_version, created_at, updated_at, trash_days, history_days) VALUES
		('shared-lib', 'z-owner', CAST(X'6c00ff' AS TEXT), CAST(X'6b00ff' AS TEXT), 'head', 5000000003, 'lib-created', 'lib-updated', 4, -1),
		('shared-lib', 'é-owner', 'other-lib', '', NULL, 0, 'other-lib-created', 'other-lib-updated', 0, 0);
	INSERT INTO published_commits (owner_user_id, library_id, commit_id, published_at, pruned) VALUES
		('z-owner', 'shared-lib', 'head', 5000000004, 0), ('z-owner', 'shared-lib', 'merge', 5000000005, 1),
		('é-owner', 'shared-lib', 'head', 5000000006, 0);
	WITH RECURSIVE n(i) AS (VALUES (1) UNION ALL SELECT i+1 FROM n WHERE i < 300)
		INSERT INTO upload_charges (id, user_id, accepted_at, bytes) SELECT i, 'z-owner', 5000000007, 5000000008+i FROM n;
	INSERT INTO published_commit_roles (owner_user_id, library_id, commit_id, role, mainline_commit_id) VALUES
		('z-owner', 'shared-lib', 'head', 'mainline', 'head'), ('z-owner', 'shared-lib', 'merge', 'merge-source', 'head'),
		('é-owner', 'shared-lib', 'head', 'mainline', 'head');
	INSERT INTO deleted_file_versions (owner_user_id, library_id, path, commit_id) VALUES
		('z-owner', 'shared-lib', '目录/文件', 'merge'), ('é-owner', 'shared-lib', '目录/文件', 'head');
	UPDATE retention_defaults SET trash_days=42, history_days=73 WHERE id=1;
	INSERT INTO trash_entries (id, owner, library, path, kind, object_id, modified, source, deleted_at, expires_at, restored) VALUES
		(12, 'z-owner', 'shared-lib', '目录', 'Dir', 'deleted-dir', 'dir-modified', 'head', 5000000009, 5000000010, 5000000011),
		(7000000000, 'z-owner', 'shared-lib', 'gone', 'File', 'gone-object', 'gone-modified', 'head', 1, 2, 0);
	DELETE FROM trash_entries WHERE id=7000000000;
	INSERT INTO trash_versions (trash_id, path, source, object_id, modified, change) VALUES
		(12, '目录/文件', 'merge', 'deleted-file', 'file-modified', 'deleted'),
		(12, '目录/文件', 'head', 'older-file', 'older-modified', 'modified');
	INSERT INTO dav_credentials (id, owner, library, name, secret, created, expires, revoked) VALUES
		('dav-current', 'z-owner', 'shared-lib', CAST(X'64006176' AS TEXT), X'00ff7879', 5000000012, 5000000013, 0),
		('dav-revoked', 'é-owner', 'shared-lib', '', X'', 1, 2, 1);
	INSERT INTO dav_locks (token, credential, path, deep, expires) VALUES ('dav-lock', 'dav-current', '/目录', 1, 5000000014);
	UPDATE server_settings SET webdav_enabled=1, history_global_capacity=59, history_user_capacity=19 WHERE id=1;
	UPDATE users SET index_generation=5000000000 WHERE id='z-owner';
	INSERT INTO index_heads VALUES ('z-owner','shared-lib',5000000000,0,'head','root');
	INSERT INTO index_items VALUES ('z-owner','shared-lib','相册/A.png',5000000000,0,'2026-11-01T01:02:03Z','a.png','photo',5000000012);
	INSERT INTO file_marks VALUES ('z-owner','shared-lib','notes',1,5000000000,'green:folder');
	INSERT INTO public_links VALUES ('key','z-owner','shared-lib','notes','head','File','',5000000001,1,7,3,5000000000);
`

func TestPostgresMetadataTransferRows(t *testing.T) {
	db := metadataTransferDestination(t)
	src := metadataTransferSource(t, metadataTransferFixture)
	dst := metadataTransferTx(t, db, nil)
	ctx := t.Context()
	want := []transferTableCount{
		{"users", 2}, {"access_tokens", 2}, {"libraries", 2}, {"published_commits", 3}, {"upload_charges", 300},
		{"published_commit_roles", 3}, {"deleted_file_versions", 2}, {"retention_defaults", 1}, {"trash_entries", 1},
		{"trash_versions", 2}, {"dav_credentials", 2}, {"dav_locks", 1}, {"server_settings", 1}, {"public_links", 1}, {"file_marks", 1},
		{"index_heads", 1}, {"index_items", 1},
	}
	metadataTransferCheckSchemaCoverage(t, src, dst)
	if err := checkTransferSourceTables(ctx, src); err != nil {
		t.Fatal(err)
	}
	if counts, err := transferSourceCounts(ctx, src); err != nil || !reflect.DeepEqual(counts, want) {
		t.Fatalf("source counts = %v, %v; want %v", counts, err, want)
	}
	if counts, err := copyTransferRows(ctx, src, dst); err != nil || !reflect.DeepEqual(counts, want) {
		t.Fatalf("copied counts = %v, %v; want %v", counts, err, want)
	}
	if err := dst.Commit(); err != nil {
		t.Fatal(err)
	}
	if counts, err := transferSourceCounts(ctx, src); err != nil || !reflect.DeepEqual(counts, want) {
		t.Fatalf("source transaction changed: %v, %v", counts, err)
	}

	checks := map[string]string{
		"users": `SELECT EXISTS (SELECT 1 FROM filecloud.users WHERE
			(id, username, username_key, password_hash, is_admin, created_at, updated_at, web_language_preference,
			web_avatar_png, totp_secret, totp_last_step, totp_pending, totp_pending_until, totp_attempt_start, totp_attempt_count)
			= ('z-owner', decode('6e00ff', 'hex'), decode('6b00fe', 'hex'), 'pw-hash', 1, 'user-created', 'user-updated', 'zh',
			decode('89504e4700ff', 'hex'), decode('000102030405060708090a0b0c0d0e0f10111213', 'hex'), 5000000000,
			decode('131211100f0e0d0c0b0a09080706050403020100', 'hex'), 5000000001, 5000000002, 4))`,
		"null user binaries": `SELECT username = ''::bytea AND web_avatar_png IS NULL AND totp_secret IS NULL AND totp_pending IS NULL
			FROM filecloud.users WHERE id='é-owner'`,
		"access_tokens": `SELECT EXISTS (SELECT 1 FROM filecloud.access_tokens WHERE
			(id, user_id, token_hash, device_name, created_at, expires_at, revoked_at)
			= (5000000000, 'z-owner', '01234567890123456789012345678901'::bytea, decode('640065', 'hex'), 'issued', 'expiry', 'revoked'))`,
		"null token revocation": `SELECT revoked_at IS NULL AND device_name = ''::bytea FROM filecloud.access_tokens WHERE id = 2`,
		"libraries": `SELECT EXISTS (SELECT 1 FROM filecloud.libraries WHERE
			(id, owner_user_id, name, name_key, head_commit_id, head_version, created_at, updated_at, trash_days, history_days)
			= ('shared-lib', 'z-owner', decode('6c00ff', 'hex'), decode('6b00ff', 'hex'), 'head', 5000000003, 'lib-created', 'lib-updated', 4, -1))`,
		"null Head": `SELECT head_commit_id IS NULL AND head_version=0 AND name_key=''::bytea
			FROM filecloud.libraries WHERE owner_user_id='é-owner' AND id='shared-lib'`,
		"published_commits": `SELECT EXISTS (SELECT 1 FROM filecloud.published_commits WHERE
			(owner_user_id, library_id, commit_id, published_at, pruned) = ('z-owner', 'shared-lib', 'merge', 5000000005, 1))`,
		"upload_charges": `SELECT COUNT(*) = 300 AND bool_and(user_id = 'z-owner' AND accepted_at = 5000000007 AND bytes = 5000000008+id)
			FROM filecloud.upload_charges`,
		"published_commit_roles": `SELECT EXISTS (SELECT 1 FROM filecloud.published_commit_roles WHERE
			(owner_user_id, library_id, commit_id, role, mainline_commit_id) = ('z-owner', 'shared-lib', 'merge', 'merge-source', 'head'))`,
		"deleted_file_versions": `SELECT EXISTS (SELECT 1 FROM filecloud.deleted_file_versions WHERE
			(owner_user_id, library_id, path, commit_id) = ('z-owner', 'shared-lib', '目录/文件', 'merge'))`,
		"retention_defaults": `SELECT (id, trash_days, history_days) = (1, 42, 73) FROM filecloud.retention_defaults`,
		"trash_entries": `SELECT (id, owner, library, path, kind, object_id, modified, source, deleted_at, expires_at, restored)
			= (12, 'z-owner', 'shared-lib', '目录', 'Dir', 'deleted-dir', 'dir-modified', 'head', 5000000009, 5000000010, 5000000011)
			FROM filecloud.trash_entries`,
		"trash_versions": `SELECT EXISTS (SELECT 1 FROM filecloud.trash_versions WHERE (trash_id, path, source, object_id, modified, change)
			= (12, '目录/文件', 'merge', 'deleted-file', 'file-modified', 'deleted'))`,
		"dav_credentials": `SELECT EXISTS (SELECT 1 FROM filecloud.dav_credentials WHERE (id, owner, library, name, secret, created, expires, revoked)
			= ('dav-current', 'z-owner', 'shared-lib', decode('64006176', 'hex'), decode('00ff7879', 'hex'), 5000000012, 5000000013, 0))`,
		"empty non-null blob": `SELECT octet_length(secret)=0 AND octet_length(name)=0 AND revoked=1 FROM filecloud.dav_credentials WHERE id='dav-revoked'`,
		"dav_locks":           `SELECT (token, credential, path, deep, expires) = ('dav-lock', 'dav-current', '/目录', 1, 5000000014) FROM filecloud.dav_locks`,
		"server_settings":     `SELECT (id, webdav_enabled, history_global_capacity, history_user_capacity) = (1, 1, 59, 19) FROM filecloud.server_settings`,
		"P1 store identity":   `SELECT store_id='target-store-id' FROM filecloud.store_identity WHERE id = 1`,
		"migration history":   `SELECT COUNT(*)=5 AND bool_and(version IN (1,2,3,4,5) AND applied_at='target-p1') FROM filecloud.schema_migrations`,
		"file index":          `SELECT h.commit_id='head' AND i.path='相册/A.png' AND i.name_key='a.png' AND i.kind='photo' AND i.size=5000000012 AND i.first_gen=u.index_generation FROM filecloud.index_items i JOIN filecloud.index_heads h USING(owner,library) JOIN filecloud.users u ON u.id=i.owner`,
		"folder appearance":   `SELECT appearance='green:folder' FROM filecloud.file_marks WHERE owner='z-owner'`,
		"link counters":       `SELECT (views,downloads,last_viewed)=(7,3,5000000000) FROM filecloud.public_links WHERE id='key'`,
		"P1 views": `SELECT COUNT(*)=2 AND bool_and(expires_at=253402300799 AND bin_deadline=5000000010 AND restored=5000000011)
			FROM filecloud.trash_content WHERE library='shared-lib'`,
	}
	for name, query := range checks {
		if !postgresSchemaTestScalar[bool](t, db, query) {
			t.Errorf("destination did not preserve %s", name)
		}
	}
	metadataTransferCheckNextIDs(t, db, [3]int64{5000000001, 301, 7000000001})
}

func TestPostgresMetadataTransferCheckSourceTables(t *testing.T) {
	for _, tc := range []struct{ name, fixture, wantErr string }{
		{"known tables and ignored non-table objects", metadataTransferMinimal + `
			ANALYZE;
			CREATE VIEW private_transfer_view AS SELECT id FROM users;
			CREATE TRIGGER private_transfer_trigger AFTER INSERT ON users BEGIN SELECT 1; END;`, ""},
		{"unknown table", `CREATE TABLE private_transfer_table(value TEXT);
			INSERT INTO private_transfer_table VALUES ('private_transfer_value');`, "unexpected SQLite table"},
		{"missing business table", `DROP TABLE dav_locks;`, "missing required SQLite table"},
		{"missing history table", `DROP TABLE schema_migrations;`, "missing required SQLite table"},
		{"extra column", `ALTER TABLE users ADD COLUMN private_transfer_column TEXT DEFAULT 'private_transfer_value';`, "unexpected SQLite column in users"},
		{"extra generated column", `ALTER TABLE users ADD COLUMN private_transfer_column TEXT AS (id) VIRTUAL;`, "unexpected SQLite column in users"},
		{"generated replacement", `ALTER TABLE users DROP COLUMN totp_pending;
			ALTER TABLE users ADD COLUMN totp_pending BLOB AS (totp_secret) VIRTUAL;`, "unexpected SQLite column in users"},
		{"missing column", `ALTER TABLE users DROP COLUMN totp_pending;`, "missing required SQLite column in users"},
		{"missing singleton", `DELETE FROM retention_defaults;`, "SQLite singleton retention_defaults must contain exactly one row with integer id 1"},
		{"wrong singleton ID", `PRAGMA ignore_check_constraints = ON; UPDATE server_settings SET id = 2020123456;`, "SQLite singleton server_settings must contain exactly one row with integer id 1"},
		{"extra singleton row", `PRAGMA ignore_check_constraints = ON; INSERT INTO retention_defaults VALUES (2020123456,30,60);`, "SQLite singleton retention_defaults must contain exactly one row with integer id 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := metadataTransferSource(t, tc.fixture)
			err := checkTransferSourceTables(t.Context(), src)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) ||
				strings.Contains(err.Error(), "private_transfer_") || strings.Contains(err.Error(), "2020123456") {
				t.Fatalf("preflight error = %v; want redacted error containing %q", err, tc.wantErr)
			}
		})
	}
}

func metadataTransferCheckSchemaCoverage(t *testing.T, src, dst *sql.Tx) {
	t.Helper()
	// Read both real schemas independently of the copier's table/column declarations.
	for _, backend := range []struct {
		tx    *sql.Tx
		query string
	}{
		{src, `SELECT s.name, c.name FROM main.sqlite_schema s JOIN pragma_table_info(s.name) c
			WHERE s.type='table' AND s.name NOT IN ('schema_migrations', 'sqlite_sequence')`},
		{dst, `SELECT c.table_name, c.column_name FROM information_schema.columns c JOIN information_schema.tables t
			USING (table_schema, table_name) WHERE c.table_schema='filecloud' AND t.table_type='BASE TABLE'
			AND c.table_name NOT IN ('schema_migrations', 'store_identity')`},
	} {
		want := make(map[[2]string]bool)
		for _, table := range transferTables {
			for _, col := range table.columns {
				key := [2]string{table.name, col.name}
				if want[key] {
					t.Fatalf("duplicate transfer column %v", key)
				}
				want[key] = true
			}
		}
		rows, err := backend.tx.QueryContext(t.Context(), backend.query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var key [2]string
			if err := rows.Scan(&key[0], &key[1]); err != nil {
				t.Fatal(err)
			}
			if !want[key] {
				t.Errorf("missing transfer column %v", key)
			}
			delete(want, key)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(want) != 0 {
			t.Errorf("copier lists columns not in schema: %v", want)
		}
	}
}

func metadataTransferCheckNextIDs(t *testing.T, db *sql.DB, want [3]int64) {
	t.Helper()
	for i, stmt := range []string{
		`INSERT INTO filecloud.access_tokens(user_id, token_hash, device_name, created_at, expires_at)
		 VALUES ('z-owner', decode(repeat('ff', 32), 'hex'), 'new-device'::bytea, 'now', 'later') RETURNING id`,
		`INSERT INTO filecloud.upload_charges(user_id, accepted_at, bytes) VALUES ('z-owner', 11, 1) RETURNING id`,
		`INSERT INTO filecloud.trash_entries(owner, library, path, kind, object_id, modified, source, deleted_at, expires_at)
		 VALUES ('z-owner','shared-lib','new','File','obj','mtime','src',1,2) RETURNING id`,
	} {
		if got := postgresSchemaTestScalar[int64](t, db, stmt); got != want[i] {
			t.Errorf("identity %d allocated %d, want %d", i, got, want[i])
		}
	}
}

const metadataTransferMinimal = `
	INSERT INTO users(id, username, username_key, password_hash, created_at, updated_at)
		VALUES ('z-owner','user','key','password','created','updated');
	INSERT INTO libraries(id, owner_user_id, name, name_key, created_at, updated_at)
		VALUES ('shared-lib','z-owner','lib','lib-key','created','updated');
`

func TestPostgresMetadataTransferSequenceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, wantErr string
		want                   [3]int64
	}{
		{
			name: "empty and nonpositive", want: [3]int64{1, 1, 1},
			fixture: `INSERT INTO upload_charges(id,user_id,accepted_at,bytes) VALUES (-8,'z-owner',1,1), (0,'z-owner',2,1);`,
		},
		{
			name: "deleted-only high water", want: [3]int64{1, 1, 7778},
			fixture: `INSERT INTO trash_entries (id,owner,library,path,kind,object_id,modified,source,deleted_at,expires_at)
				VALUES (7777,'z-owner','shared-lib','gone','File','obj','mtime','src',1,2); DELETE FROM trash_entries;`,
		},
		{
			name: "last representable identity", want: [3]int64{9223372036854775807, 9223372036854775807, 9223372036854775807},
			fixture: `INSERT INTO access_tokens(id,user_id,token_hash,device_name,created_at,expires_at)
				VALUES (9223372036854775806,'z-owner',zeroblob(32),'dev','now','later');
				INSERT INTO upload_charges(id,user_id,accepted_at,bytes) VALUES (9223372036854775806,'z-owner',1,1);
				INSERT INTO sqlite_sequence(name,seq) VALUES ('trash_entries',9223372036854775806);`,
		},
		{
			name: "exhausted deleted high water", wantErr: "no representable next identity for trash_entries",
			fixture: `INSERT INTO upload_charges(id,user_id,accepted_at,bytes) VALUES (17,'z-owner',1,1);
				INSERT INTO sqlite_sequence(name,seq) VALUES ('trash_entries',9223372036854775807);`,
		},
		{
			name: "noninteger high water", wantErr: "incompatible SQLite sequence for trash_entries",
			fixture: `INSERT INTO sqlite_sequence(name,seq) VALUES ('trash_entries','secret-not-an-integer');`,
		},
		{
			name: "duplicate high water", wantErr: "incompatible SQLite sequence for trash_entries",
			fixture: `INSERT INTO sqlite_sequence(name,seq) VALUES ('trash_entries',11), ('trash_entries',21);`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := metadataTransferDestination(t)
			src := metadataTransferSource(t, metadataTransferMinimal+tc.fixture)
			dst := metadataTransferTx(t, db, nil)
			counts, err := copyTransferRows(t.Context(), src, dst)
			if tc.wantErr != "" {
				metadataTransferCheckError(t, counts, err, tc.wantErr, "secret-not-an-integer")
				metadataTransferCheckRollback(t, db, dst)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := dst.Commit(); err != nil {
				t.Fatal(err)
			}
			metadataTransferCheckNextIDs(t, db, tc.want)
		})
	}
}

func TestPostgresMetadataTransferRejectsIncompatibleRows(t *testing.T) {
	for _, tc := range []struct{ name, fixture, wantErr string }{
		{"NUL in PG text", `UPDATE users SET password_hash = 'secret-raw-value' || char(0) || 'suffix';`, "users.password_hash: incompatible value"},
		{"invalid UTF-8 in PG text", `UPDATE users SET password_hash = 'secret-raw-value' || CAST(X'FF' AS TEXT);`, "users.password_hash: incompatible value"},
		{"wrong TOTP storage class", `UPDATE users SET totp_secret = 'secret-raw-value1234';`, "users.totp_secret: incompatible value"},
		{"P1 integer overflow", `UPDATE libraries SET history_days=2147483648;`, "libraries.history_days: incompatible value"},
		{"orphaned relationship", `PRAGMA foreign_keys = OFF;
			INSERT INTO access_tokens (user_id,token_hash,device_name,created_at,expires_at)
			VALUES ('secret-raw-value',zeroblob(32),'dev','now','later');`, "insert PostgreSQL access_tokens failed (SQLSTATE 23503)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := metadataTransferDestination(t)
			src := metadataTransferSource(t, metadataTransferMinimal+tc.fixture)
			dst := metadataTransferTx(t, db, nil)
			counts, err := copyTransferRows(t.Context(), src, dst)
			metadataTransferCheckError(t, counts, err, tc.wantErr, "secret-raw-value")
			metadataTransferCheckRollback(t, db, dst)
		})
	}
}

func TestPostgresMetadataTransferVerifiesDestinationContent(t *testing.T) {
	for _, tc := range []struct{ table, change string }{
		{"libraries", `UPDATE filecloud.libraries SET head_version=head_version+1 WHERE owner_user_id='z-owner';`},
		{"users", `UPDATE filecloud.users SET totp_secret=decode(repeat('55', 20), 'hex') WHERE id='z-owner';`},
		{"access_tokens", `UPDATE filecloud.access_tokens SET revoked_at='' WHERE revoked_at IS NULL;`},
	} {
		t.Run(tc.table, func(t *testing.T) {
			db := metadataTransferDestination(t)
			src := metadataTransferSource(t, metadataTransferFixture)
			// Change existing rows after their individual inserts; counts alone would pass.
			postgresSchemaTestExec(t, db, `CREATE FUNCTION filecloud.transfer_test_change() RETURNS trigger LANGUAGE plpgsql
				AS $$ BEGIN `+tc.change+` RETURN NEW; END; $$;
				CREATE TRIGGER transfer_test_change AFTER INSERT ON filecloud.server_settings
				FOR EACH ROW EXECUTE FUNCTION filecloud.transfer_test_change()`)
			dst := metadataTransferTx(t, db, nil)
			counts, err := copyTransferRows(t.Context(), src, dst)
			metadataTransferCheckError(t, counts, err, "verification mismatch for "+tc.table, "pw-hash")
			metadataTransferCheckRollback(t, db, dst)
		})
	}
}

func metadataTransferCheckError(t *testing.T, counts []transferTableCount, err error, wantErr, sensitive string) {
	t.Helper()
	if counts != nil || err == nil || !strings.Contains(err.Error(), wantErr) || strings.Contains(err.Error(), sensitive) {
		t.Fatalf("copy = %v, %v; want no counts and redacted error containing %q", counts, err, wantErr)
	}
}

func metadataTransferCheckRollback(t *testing.T, db *sql.DB, dst *sql.Tx) {
	t.Helper()
	if err := dst.Rollback(); err != nil {
		t.Fatal(err)
	}
	queries := []string{
		`SELECT COUNT(*)=0 FROM filecloud.users`,
		`SELECT COUNT(*)=0 FROM filecloud.libraries`,
		`SELECT COUNT(*)=0 FROM filecloud.upload_charges`,
		`SELECT trash_days=30 AND history_days=60 FROM filecloud.retention_defaults WHERE id=1`,
		`SELECT webdav_enabled=0 AND history_global_capacity=50 AND history_user_capacity=20 FROM filecloud.server_settings WHERE id=1`,
	}
	for _, seq := range []string{"access_tokens_id_seq", "upload_charges_id_seq", "trash_entries_id_seq"} {
		queries = append(queries, `SELECT last_value=1 AND NOT is_called FROM filecloud.`+seq)
	}
	for _, query := range queries {
		if !postgresSchemaTestScalar[bool](t, db, query) {
			t.Errorf("rollback did not preserve P1 baseline: %s", query)
		}
	}
}

func TestPostgresMetadataTransferLeavesTransactionOwnershipToCaller(t *testing.T) {
	db := metadataTransferDestination(t)
	src := metadataTransferSource(t, metadataTransferFixture)
	dst := metadataTransferTx(t, db, nil)
	if _, err := copyTransferRows(t.Context(), src, dst); err != nil {
		t.Fatal(err)
	}
	metadataTransferCheckRollback(t, db, dst)
	if err := src.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := transferSourceCounts(t.Context(), src); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("closed source error = %v, want ErrTxDone", err)
	}
}
