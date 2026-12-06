package clientapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// A per-user registry coordinates otherwise independent client databases. Bind and
// unbind hold the owning database's worktree lock while changing a claim.
func openWorktreeRegistry(tree string) (*sql.DB, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "filecloud", "bindings")
	if tree != "" && worktreeContains(tree, dir) {
		return nil, fmt.Errorf("%w: worktree contains the local binding registry", errWorktreeOverlap)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := openClientDB(filepath.Join(dir, "claims.db"), false)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS claims(worktree TEXT PRIMARY KEY, client_dir TEXT NOT NULL)`); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func claimWorktree(ctx context.Context, clientDir, tree string) error {
	db, err := openWorktreeRegistry(tree)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owned bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM claims WHERE worktree=? AND client_dir=?)`, tree, clientDir).Scan(&owned); err != nil || owned {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT worktree,client_dir FROM claims`)
	if err != nil {
		return err
	}
	defer rows.Close()
	info, err := os.Stat(tree)
	if err != nil {
		return err
	}
	var stale []string
	for rows.Next() {
		var other, owner string
		if err := rows.Scan(&other, &owner); err != nil {
			return err
		}
		if !worktreeContains(other, tree) && !worktreeContains(tree, other) {
			alias, err := os.Stat(other)
			if err != nil || !os.SameFile(alias, info) {
				continue
			}
		}
		if _, err := os.Stat(filepath.Join(owner, _clientDatabaseName)); errors.Is(err, os.ErrNotExist) {
			stale = append(stale, other)
			continue
		}
		return fmt.Errorf("%w: %s (client directory %s)", errWorktreeOverlap, other, owner)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, path := range stale {
		if _, err := tx.ExecContext(ctx, `DELETE FROM claims WHERE worktree=?`, path); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO claims VALUES(?,?)`, tree, clientDir); err != nil {
		return err
	}
	return tx.Commit()
}

func releaseWorktreeClaim(ctx context.Context, clientDir, tree string) error {
	db, err := openWorktreeRegistry("")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `DELETE FROM claims WHERE worktree=? AND client_dir=?`, tree, clientDir)
	return err
}

func releaseUnusedClaim(ctx context.Context, clientDir, tree string) error {
	path := filepath.Join(clientDir, _clientDatabaseName)
	server, _, err := readWorktreeScope(ctx, path, tree)
	if err != nil {
		return err
	}
	if server != "" {
		return nil
	}
	return releaseWorktreeClaim(ctx, clientDir, tree)
}
