package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

type transferTableCount struct {
	Name string
	Rows int64
}

type transferColumnKind byte

const (
	transferText transferColumnKind = iota + 1
	transferName                    // SQLite TEXT to PostgreSQL bytea; preserve free-form bytes.
	transferBlob
	transferInt32
	transferInt64
)

type transferColumn struct {
	name string
	kind transferColumnKind
}

type transferTable struct {
	name      string
	columns   []transferColumn
	key       string
	singleton bool
	sequence  string
}

// SQLite v18 business tables in foreign-key order, with the primary keys used
// on both sides for verification. P1 owns the views, triggers and bookkeeping.
var transferTables = []transferTable{
	{name: "users", key: "id", columns: []transferColumn{
		{"id", transferText}, {"username", transferName}, {"username_key", transferName}, {"password_hash", transferText},
		{"is_admin", transferInt32}, {"created_at", transferText}, {"updated_at", transferText},
		{"web_language_preference", transferText}, {"web_avatar_png", transferBlob},
		{"totp_secret", transferBlob}, {"totp_last_step", transferInt64}, {"totp_pending", transferBlob},
		{"totp_pending_until", transferInt64}, {"totp_attempt_start", transferInt64}, {"totp_attempt_count", transferInt32}, {"index_generation", transferInt64},
	}},
	{name: "access_tokens", key: "id", sequence: "access_tokens_id_seq", columns: []transferColumn{
		{"id", transferInt64}, {"user_id", transferText}, {"token_hash", transferBlob}, {"device_name", transferName},
		{"created_at", transferText}, {"expires_at", transferText}, {"revoked_at", transferText}, {"last_seen", transferText}, {"client_type", transferText},
	}},
	{name: "libraries", key: "owner_user_id, id", columns: []transferColumn{
		{"id", transferText}, {"owner_user_id", transferText}, {"name", transferName}, {"name_key", transferName},
		{"head_commit_id", transferText}, {"head_version", transferInt64}, {"created_at", transferText},
		{"updated_at", transferText}, {"trash_days", transferInt32}, {"history_days", transferInt32}, {"deleted_until", transferInt64},
	}},
	{name: "published_commits", key: "owner_user_id, library_id, commit_id", columns: []transferColumn{
		{"owner_user_id", transferText}, {"library_id", transferText}, {"commit_id", transferText},
		{"published_at", transferInt64}, {"pruned", transferInt32},
	}},
	{name: "upload_charges", key: "id", sequence: "upload_charges_id_seq", columns: []transferColumn{
		{"id", transferInt64}, {"user_id", transferText}, {"accepted_at", transferInt64}, {"bytes", transferInt64},
	}},
	{name: "published_commit_roles", key: "owner_user_id, library_id, commit_id", columns: []transferColumn{
		{"owner_user_id", transferText}, {"library_id", transferText}, {"commit_id", transferText},
		{"role", transferText}, {"mainline_commit_id", transferText},
	}},
	{name: "deleted_file_versions", key: "owner_user_id, library_id, path, commit_id", columns: []transferColumn{
		{"owner_user_id", transferText}, {"library_id", transferText}, {"path", transferText}, {"commit_id", transferText},
	}},
	{name: "retention_defaults", key: "id", singleton: true, columns: []transferColumn{
		{"id", transferInt32}, {"trash_days", transferInt32}, {"history_days", transferInt32},
	}},
	{name: "trash_entries", key: "id", sequence: "trash_entries_id_seq", columns: []transferColumn{
		{"id", transferInt64}, {"owner", transferText}, {"library", transferText}, {"path", transferText},
		{"kind", transferText}, {"object_id", transferText}, {"modified", transferText}, {"source", transferText},
		{"deleted_at", transferInt64}, {"expires_at", transferInt64}, {"restored", transferInt64},
	}},
	{name: "trash_versions", key: "trash_id, path, source", columns: []transferColumn{
		{"trash_id", transferInt64}, {"path", transferText}, {"source", transferText}, {"object_id", transferText},
		{"modified", transferText}, {"change", transferText},
	}},
	{name: "dav_credentials", key: "id", columns: []transferColumn{
		{"id", transferText}, {"owner", transferText}, {"library", transferText}, {"name", transferName}, {"secret", transferBlob},
		{"created", transferInt64}, {"expires", transferInt64}, {"revoked", transferInt32},
	}},
	{name: "dav_locks", key: "token", columns: []transferColumn{
		{"token", transferText}, {"credential", transferText}, {"path", transferText}, {"deep", transferInt32}, {"expires", transferInt64},
	}},
	{name: "server_settings", key: "id", singleton: true, columns: []transferColumn{
		{"id", transferInt32}, {"webdav_enabled", transferInt32},
		{"history_global_capacity", transferInt32}, {"history_user_capacity", transferInt32},
	}},
	{name: "public_links", key: "id", columns: []transferColumn{
		{"id", transferText}, {"owner", transferText}, {"library", transferText}, {"path", transferText},
		{"snapshot", transferText}, {"kind", transferText}, {"password_hash", transferText}, {"expires", transferInt64}, {"remaining", transferInt32},
		{"views", transferInt64}, {"downloads", transferInt64}, {"last_viewed", transferInt64},
	}},
	{name: "file_marks", key: "owner, library, path", columns: []transferColumn{
		{"owner", transferText}, {"library", transferText}, {"path", transferText}, {"favorite", transferInt32}, {"visited", transferInt64}, {"appearance", transferText},
	}},
	{name: "index_heads", key: "owner, library, first_gen", columns: []transferColumn{
		{"owner", transferText}, {"library", transferText}, {"first_gen", transferInt64}, {"last_gen", transferInt64},
		{"commit_id", transferText}, {"root_id", transferText},
	}},
	{name: "index_items", key: "owner, library, path, first_gen", columns: []transferColumn{
		{"owner", transferText}, {"library", transferText}, {"path", transferText}, {"first_gen", transferInt64}, {"last_gen", transferInt64},
		{"modified", transferText}, {"name_key", transferText}, {"kind", transferText}, {"size", transferInt64},
	}},
}

// checkTransferSourceTables rejects tables or columns that the fixed v18 copy
// would otherwise omit. Run it on the same snapshot used for counting or copying.
func checkTransferSourceTables(ctx context.Context, src *sql.Tx) error {
	expected := map[string]bool{"schema_migrations": true}
	for _, table := range transferTables {
		expected[table.name] = true
	}
	rows, err := src.QueryContext(ctx, `SELECT name FROM main.sqlite_schema WHERE type = 'table'
		AND name NOT IN ('sqlite_sequence', 'sqlite_stat1', 'sqlite_stat2', 'sqlite_stat3', 'sqlite_stat4')`)
	if err != nil {
		return transferRowsDBError("inspect SQLite tables in", "main", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return transferRowsDBError("inspect SQLite tables in", "main", err)
		}
		if !expected[name] {
			return errors.New("metadata transfer: unexpected SQLite table")
		}
		delete(expected, name)
	}
	if err := rows.Err(); err != nil {
		return transferRowsDBError("inspect SQLite tables in", "main", err)
	}
	if len(expected) != 0 {
		return errors.New("metadata transfer: missing required SQLite table")
	}

	for _, table := range transferTables {
		if err := checkTransferSourceColumns(ctx, src, table); err != nil {
			return err
		}
		if table.singleton {
			var valid bool
			if err := src.QueryRowContext(ctx, `SELECT COUNT(*) = 1 AND
				COUNT(*) FILTER (WHERE typeof(id) = 'integer' AND id = 1) = 1 FROM main.`+table.name).Scan(&valid); err != nil {
				return transferRowsDBError("inspect SQLite singleton", table.name, err)
			}
			if !valid {
				return fmt.Errorf("metadata transfer: SQLite singleton %s must contain exactly one row with integer id 1", table.name)
			}
		}
	}
	return nil
}

func checkTransferSourceColumns(ctx context.Context, src *sql.Tx, table transferTable) error {
	expected := make(map[string]bool, len(table.columns))
	for _, col := range table.columns {
		expected[col.name] = true
	}
	rows, err := src.QueryContext(ctx, `SELECT name, hidden FROM pragma_table_xinfo(?, 'main')`, table.name)
	if err != nil {
		return transferRowsDBError("inspect SQLite columns in", table.name, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var hidden int
		if err := rows.Scan(&name, &hidden); err != nil {
			return transferRowsDBError("inspect SQLite columns in", table.name, err)
		}
		if !expected[name] || hidden != 0 {
			return fmt.Errorf("metadata transfer: unexpected SQLite column in %s", table.name)
		}
		delete(expected, name)
	}
	if err := rows.Err(); err != nil {
		return transferRowsDBError("inspect SQLite columns in", table.name, err)
	}
	if len(expected) != 0 {
		return fmt.Errorf("metadata transfer: missing required SQLite column in %s", table.name)
	}
	return nil
}

func transferSourceCounts(ctx context.Context, src *sql.Tx) ([]transferTableCount, error) {
	counts := make([]transferTableCount, 0, len(transferTables))
	for _, table := range transferTables {
		var n int64
		if err := src.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.`+table.name).Scan(&n); err != nil {
			return nil, transferRowsDBError("count SQLite", table.name, err)
		}
		counts = append(counts, transferTableCount{Name: table.name, Rows: n})
	}
	return counts, nil
}

// copyTransferRows copies a pinned SQLite v18 snapshot into a fresh PostgreSQL schema.
// The caller owns both transactions and must roll back the destination on any error.
func copyTransferRows(ctx context.Context, src, dst *sql.Tx) ([]transferTableCount, error) {
	var encoding string
	if err := src.QueryRowContext(ctx, `PRAGMA main.encoding`).Scan(&encoding); err != nil {
		return nil, transferRowsDBError("read SQLite encoding for", "main", err)
	}
	// The SQLite BINARY indexes and PostgreSQL's C collation must order text keys by the
	// same UTF-8 bytes. Reject other SQLite encodings rather than compare unlike orders.
	if encoding != "UTF-8" {
		return nil, errors.New("metadata transfer requires UTF-8 SQLite encoding")
	}

	source := make([]transferFingerprint, 0, len(transferTables))
	for _, table := range transferTables {
		if table.singleton {
			if _, err := dst.ExecContext(ctx, `DELETE FROM filecloud.`+table.name); err != nil {
				return nil, transferRowsDBError("remove P1 default for", table.name, err)
			}
		}
		batch := newTransferInsertBatch(ctx, dst, table)
		fingerprint, err := scanTransferTable(ctx, src, table, true, batch.append)
		if err != nil {
			return nil, err
		}
		if err := batch.flush(); err != nil {
			return nil, err
		}
		source = append(source, fingerprint)
	}

	counts := make([]transferTableCount, 0, len(transferTables))
	// Verify after all inserts, so this also detects a later write changing an
	// already copied table. Do not return either digest or raw row values.
	for i, table := range transferTables {
		actual, err := scanTransferTable(ctx, dst, table, false, nil)
		if err != nil {
			return nil, err
		}
		if actual != source[i] {
			return nil, fmt.Errorf("metadata transfer verification mismatch for %s", table.name)
		}
		counts = append(counts, transferTableCount{Name: table.name, Rows: actual.rows})
	}
	for _, table := range transferTables {
		if table.sequence != "" {
			if err := restoreTransferSequence(ctx, src, dst, table); err != nil {
				return nil, err
			}
		}
	}
	return counts, nil
}

func (table transferTable) columnList() string {
	names := make([]string, 0, len(table.columns))
	for _, col := range table.columns {
		names = append(names, col.name)
	}
	return strings.Join(names, ", ")
}

type transferFingerprint struct {
	rows int64
	sum  [sha256.Size]byte
}

func scanTransferTable(ctx context.Context, tx *sql.Tx, table transferTable, source bool, consume func([]any, int64) error) (transferFingerprint, error) {
	schema, action := "filecloud.", "verify PostgreSQL"
	if source {
		schema, action = "main.", "read SQLite"
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+table.columnList()+` FROM `+schema+table.name+` ORDER BY `+table.key)
	if err != nil {
		return transferFingerprint{}, transferRowsDBError(action, table.name, err)
	}
	defer rows.Close()
	values := make([]any, len(table.columns))
	dest := make([]any, len(values))
	for i := range values {
		dest[i] = &values[i]
	}
	digest := sha256.New()
	var result transferFingerprint
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return transferFingerprint{}, transferRowsDBError(action, table.name, err)
		}
		var size int64
		for i, col := range table.columns {
			value, valid := col.normalize(values[i], source)
			if !valid {
				return transferFingerprint{}, fmt.Errorf("metadata transfer: %s %s.%s: incompatible value", action, table.name, col.name)
			}
			values[i] = value
			size += writeTransferValue(digest, value)
		}
		result.rows++
		if consume != nil {
			if err := consume(values, size); err != nil {
				return transferFingerprint{}, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return transferFingerprint{}, transferRowsDBError(action, table.name, err)
	}
	digest.Sum(result.sum[:0])
	return result, nil
}

func (col transferColumn) normalize(value any, source bool) (any, bool) {
	// Do not let database/sql coerce SQLite's dynamic storage classes. NULL
	// passes as NULL; P1 constraints enforce which columns may contain it.
	if value == nil {
		return nil, true
	}
	switch col.kind {
	case transferText:
		v, ok := value.(string)
		return v, ok && utf8.ValidString(v) && strings.IndexByte(v, 0) == -1
	case transferName:
		if source {
			v, ok := value.(string)
			return []byte(v), ok
		}
		fallthrough
	case transferBlob:
		v, ok := value.([]byte)
		if ok && v == nil {
			// SQLite returns a typed nil slice for an empty BLOB, unlike SQL NULL.
			v = []byte{}
		}
		return v, ok
	case transferInt32, transferInt64:
		v, ok := value.(int64)
		return v, ok && (col.kind == transferInt64 || (v >= math.MinInt32 && v <= math.MaxInt32))
	}
	return nil, false
}

// The row layout is fixed per table. Each value has a type tag and a fixed
// width or an explicit length, so NULL, empty and different field splits differ.
func writeTransferValue(digest hash.Hash, value any) int64 {
	var prefix [9]byte
	switch v := value.(type) {
	case nil:
		digest.Write(prefix[:1])
		return 1
	case int64:
		prefix[0] = 'i'
		binary.BigEndian.PutUint64(prefix[1:], uint64(v))
		digest.Write(prefix[:])
		return 9
	case string:
		prefix[0] = 't'
		binary.BigEndian.PutUint64(prefix[1:], uint64(len(v)))
		digest.Write(prefix[:])
		digest.Write([]byte(v))
		return 9 + int64(len(v))
	case []byte:
		prefix[0] = 'b'
		binary.BigEndian.PutUint64(prefix[1:], uint64(len(v)))
		digest.Write(prefix[:])
		digest.Write(v)
		return 9 + int64(len(v))
	}
	panic("unsupported normalized metadata transfer value")
}

const (
	transferInsertBatchRows  = 256
	transferInsertBatchBytes = 4 << 20
)

type transferInsertBatch struct {
	ctx    context.Context
	tx     *sql.Tx
	table  transferTable
	prefix string
	args   []any
	size   int64
}

func newTransferInsertBatch(ctx context.Context, tx *sql.Tx, table transferTable) *transferInsertBatch {
	return &transferInsertBatch{
		ctx: ctx, tx: tx, table: table,
		prefix: `INSERT INTO filecloud.` + table.name + ` (` + table.columnList() + `) VALUES `,
	}
}

func (b *transferInsertBatch) append(values []any, size int64) error {
	if len(b.args) != 0 && (len(b.args)/len(values) >= transferInsertBatchRows || b.size+size > transferInsertBatchBytes) {
		if err := b.flush(); err != nil {
			return err
		}
	}
	b.args = append(b.args, values...)
	b.size += size
	return nil
}

func (b *transferInsertBatch) flush() error {
	if len(b.args) == 0 {
		return nil
	}
	var query strings.Builder
	query.WriteString(b.prefix)
	var number [20]byte
	for i := range b.args {
		if i%len(b.table.columns) == 0 {
			if i != 0 {
				query.WriteByte(',')
			}
			query.WriteByte('(')
		} else {
			query.WriteByte(',')
		}
		query.WriteByte('$')
		query.Write(strconv.AppendInt(number[:0], int64(i+1), 10))
		if (i+1)%len(b.table.columns) == 0 {
			query.WriteByte(')')
		}
	}
	if _, err := b.tx.ExecContext(b.ctx, query.String(), b.args...); err != nil {
		return transferRowsDBError("insert PostgreSQL", b.table.name, err)
	}
	clear(b.args)
	b.args = b.args[:0]
	b.size = 0
	return nil
}

func restoreTransferSequence(ctx context.Context, src, dst *sql.Tx, table transferTable) error {
	var maxID int64
	if err := src.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM main.`+table.name).Scan(&maxID); err != nil {
		return transferRowsDBError("read SQLite maximum ID for", table.name, err)
	}
	high := max(maxID, 0)
	if table.name == "trash_entries" {
		// AUTOINCREMENT never reuses committed IDs, even if all rows were deleted.
		var count int64
		var value any
		if err := src.QueryRowContext(ctx, `SELECT COUNT(*), MAX(seq) FROM main.sqlite_sequence WHERE name = 'trash_entries'`).Scan(&count, &value); err != nil {
			return transferRowsDBError("read SQLite sequence for", table.name, err)
		}
		if count != 0 {
			seq, ok := value.(int64)
			if count != 1 || !ok || seq < 0 {
				return errors.New("metadata transfer: incompatible SQLite sequence for trash_entries")
			}
			high = max(high, seq)
		}
	}
	if high == math.MaxInt64 {
		return fmt.Errorf("metadata transfer: no representable next identity for %s", table.name)
	}
	next := high + 1
	sequence := `filecloud.` + table.sequence
	// RESTART (unlike setval) is transactional. Reading state (unlike nextval)
	// verifies the restart without consuming the first available ID.
	if _, err := dst.ExecContext(ctx, `ALTER SEQUENCE `+sequence+` RESTART WITH `+strconv.FormatInt(next, 10)); err != nil {
		return transferRowsDBError("restart PostgreSQL identity for", table.name, err)
	}
	var last int64
	var called bool
	if err := dst.QueryRowContext(ctx, `SELECT last_value, is_called FROM `+sequence).Scan(&last, &called); err != nil {
		return transferRowsDBError("verify PostgreSQL identity for", table.name, err)
	}
	if last != next || called {
		return fmt.Errorf("metadata transfer: PostgreSQL identity verification mismatch for %s", table.name)
	}
	return nil
}

func transferRowsDBError(action, table string, err error) error {
	// Driver messages may contain credentials, paths, or database row values.
	for _, safe := range []error{context.Canceled, context.DeadlineExceeded, sql.ErrTxDone, errPostgresOwnershipLost} {
		if errors.Is(err, safe) {
			return fmt.Errorf("metadata transfer: %s %s: %w", action, table, safe)
		}
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && postgresSQLState.MatchString(pgErr.Code) {
		return fmt.Errorf("metadata transfer: %s %s failed (SQLSTATE %s)", action, table, pgErr.Code)
	}
	return fmt.Errorf("metadata transfer: %s %s failed", action, table)
}
