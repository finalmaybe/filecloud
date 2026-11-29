package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	// ErrUsernameExists reports a canonical username uniqueness conflict.
	ErrUsernameExists = errors.New("username already exists")
	// ErrUserNotFound reports that the requested account does not exist.
	ErrUserNotFound   = errors.New("user not found")
	ErrAccountChanged = errors.New("account or library count changed")
	ErrAccountCleanup = errors.New("account deleted but object cleanup incomplete")
	// ErrSessionNotFound reports that a token does not identify an active session.
	ErrSessionNotFound = errors.New("session not found")
	// ErrPasswordChanged reports that the verified account or its hash is no longer current.
	ErrPasswordChanged = errors.New("verified password no longer current")
)

// User is the authentication data for one canonical username.
type User struct {
	ID           string
	Username     string
	PasswordHash string
}

// AccountSummary contains the non-secret fields used by the account directory.
type AccountSummary struct {
	ID, Username string
	CreatedAt    time.Time
	LibraryCount int
	TOTPEnabled  bool
}

func (s *Store) ListAccounts(ctx context.Context) ([]AccountSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, username, created_at,
		(SELECT COUNT(*) FROM libraries WHERE owner_user_id=users.id), totp_secret IS NOT NULL
		FROM users ORDER BY username_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []AccountSummary
	for rows.Next() {
		var account AccountSummary
		var created string
		if err := rows.Scan(&account.ID, &account.Username, &created, &account.LibraryCount, &account.TOTPEnabled); err != nil {
			return nil, err
		}
		account.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

// DeleteAccount deletes the confirmed owner and cascades all library metadata and credentials.
func (s *Store) DeleteAccount(ctx context.Context, id string, libraryCount int) error {
	if !validObjectScopeID(id) || !filepath.IsLocal(id) {
		return ErrUserNotFound
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id=?
		AND (SELECT COUNT(*) FROM libraries WHERE owner_user_id=users.id)=?`, id, libraryCount)
	if err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAccountChanged
	}
	// Unlink only after SQLite commits: a failed cascade must leave live files intact.
	if err := os.RemoveAll(filepath.Join(s.objectsDir, id)); err != nil {
		return errors.Join(ErrAccountCleanup, err)
	}
	return nil
}

// CanonicalUsername returns the NFC display form and its NFC case-fold key.
func CanonicalUsername(username string) (display, key string) {
	display = norm.NFC.String(username)
	return display, norm.NFC.String(cases.Fold().String(display))
}

// CreateUser inserts a locally managed user.
func (s *Store) CreateUser(ctx context.Context, user User, now time.Time) error {
	display, key := CanonicalUsername(user.Username)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO users(id, username, username_key, password_hash, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		user.ID, display, key, user.PasswordHash, formatTime(now), formatTime(now))
	if err != nil {
		if isUsernameConflict(err) {
			return ErrUsernameExists
		}
		return fmt.Errorf("create user: %w", err)
	}
	return nil
}

func isUsernameConflict(err error) bool {
	sqliteErr, ok := errors.AsType[*sqlite.Error](err)
	return ok && sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

// RenameUser changes the login username without changing the account's ID or sessions.
func (s *Store) RenameUser(ctx context.Context, userID, username string, now time.Time) error {
	display, key := CanonicalUsername(username)
	result, err := s.db.ExecContext(ctx, `UPDATE users SET username = ?, username_key = ?, updated_at = ? WHERE id = ?`,
		display, key, formatTime(now), userID)
	if isUsernameConflict(err) {
		return ErrUsernameExists
	}
	if err != nil {
		return fmt.Errorf("rename user: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read rename user result: %w", err)
	}
	if changed == 0 {
		return ErrUserNotFound
	}
	return nil
}

// ResetPassword replaces a password hash and revokes every active token atomically.
func (s *Store) ResetPassword(ctx context.Context, username, passwordHash string, now time.Time) error {
	_, key := CanonicalUsername(username)
	return s.updateAccountAndRevokeSessions(ctx, now, `
		UPDATE users SET password_hash = ?, updated_at = ?, totp_pending = NULL, totp_pending_until = 0
		WHERE username_key = ? RETURNING id`,
		passwordHash, formatTime(now), key)
}

// ChangePassword updates the authenticated account only while its verified hash is current.
func (s *Store) ChangePassword(ctx context.Context, verified User, passwordHash string, now time.Time) error {
	err := s.updateAccountAndRevokeSessions(ctx, now, `
		UPDATE users SET password_hash = ?, updated_at = ?, totp_pending = NULL, totp_pending_until = 0
		WHERE id = ? AND password_hash = ? RETURNING id`,
		passwordHash, formatTime(now), verified.ID, verified.PasswordHash)
	if errors.Is(err, ErrUserNotFound) {
		return ErrPasswordChanged
	}
	return err
}

func (s *Store) updateAccountAndRevokeSessions(ctx context.Context, now time.Time, update string, args ...any) (retErr error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin account security update: %w", err)
	}
	defer func() {
		if retErr != nil {
			rollbackErr := tx.Rollback()
			if !errors.Is(rollbackErr, sql.ErrTxDone) {
				retErr = errors.Join(retErr, rollbackErr)
			}
		}
	}()
	if err := updateAccountAndRevokeSessionsTx(ctx, tx, now, update, args...); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account security update: %w", err)
	}
	return nil
}

func updateAccountAndRevokeSessionsTx(ctx context.Context, tx *sql.Tx, now time.Time, update string, args ...any) error {
	var userID string
	err := tx.QueryRowContext(ctx, update, args...).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("update account security: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE access_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		formatTime(now), userID); err != nil {
		return fmt.Errorf("revoke sessions after account security update: %w", err)
	}
	return nil
}

// FindUserByUsername finds a user by its NFC case-fold key.
func (s *Store) FindUserByUsername(ctx context.Context, username string) (User, error) {
	_, key := CanonicalUsername(username)
	return scanUser(s.db.QueryRowContext(ctx,
		"SELECT id, username, password_hash FROM users WHERE username_key = ?", key))
}

// FindUserByID returns the authentication data for a stable account ID.
func (s *Store) FindUserByID(ctx context.Context, userID string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		"SELECT id, username, password_hash FROM users WHERE id = ?", userID))
}

func scanUser(row *sql.Row) (User, error) {
	var user User
	err := row.Scan(&user.ID, &user.Username, &user.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("find user: %w", err)
	}
	return user, nil
}

// CreateSession persists only the access token hash.
func (s *Store) CreateSession(ctx context.Context, userID string, tokenHash [sha256.Size]byte, deviceName string, now, expiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO access_tokens(user_id, token_hash, device_name, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`, userID, tokenHash[:], deviceName, formatTime(now), formatTime(expiresAt))
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// CreateVerifiedSession stores the token only while the password is current and TOTP is disabled.
func (s *Store) CreateVerifiedSession(ctx context.Context, user User, tokenHash [sha256.Size]byte, device string, now, expires time.Time) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO access_tokens(user_id,token_hash,device_name,created_at,expires_at)
		SELECT id,?,?,?,? FROM users WHERE id=? AND password_hash=? AND totp_secret IS NULL`,
		tokenHash[:], device, formatTime(now), formatTime(expires), user.ID, user.PasswordHash)
	return requireAffectedRow(res, err, ErrSessionNotFound)
}

// FindActiveSession returns the user owning an active, unexpired token hash.
func (s *Store) FindActiveSession(ctx context.Context, tokenHash [sha256.Size]byte, now time.Time) (string, error) {
	var userID string
	err := s.db.QueryRowContext(ctx, `
		SELECT user_id FROM access_tokens
		WHERE token_hash = ? AND revoked_at IS NULL AND expires_at > ?`,
		tokenHash[:], formatTime(now)).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSessionNotFound
	}
	if err != nil {
		return "", fmt.Errorf("find active session: %w", err)
	}
	return userID, nil
}

// RevokeSession revokes an active, unexpired token. It returns false uniformly otherwise.
func (s *Store) RevokeSession(ctx context.Context, tokenHash [sha256.Size]byte, now time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE access_tokens SET revoked_at = ?
		WHERE token_hash = ? AND revoked_at IS NULL AND expires_at > ?`,
		formatTime(now), tokenHash[:], formatTime(now))
	if err != nil {
		return false, fmt.Errorf("revoke session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read revoke result: %w", err)
	}
	return changed == 1, nil
}

func formatTime(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.000000000Z")
}
