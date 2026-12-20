package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"
)

var totpMigration = []string{
	`ALTER TABLE users ADD COLUMN totp_secret BLOB CHECK(totp_secret IS NULL OR length(totp_secret) = 20)`,
	`ALTER TABLE users ADD COLUMN totp_last_step INTEGER NOT NULL DEFAULT -1`,
	`ALTER TABLE users ADD COLUMN totp_pending BLOB CHECK(totp_pending IS NULL OR length(totp_pending) = 20)`,
	`ALTER TABLE users ADD COLUMN totp_pending_until INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE users ADD COLUMN totp_attempt_start INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE users ADD COLUMN totp_attempt_count INTEGER NOT NULL DEFAULT 0`,
}

const TOTPAttemptWindow = 5 * time.Minute

var (
	ErrTOTPState      = errors.New("TOTP setup or account credentials changed")
	ErrTOTPLimit      = errors.New("too many TOTP attempts")
	ErrTOTPNotEnabled = errors.New("target account does not have TOTP enabled")
)

// TOTPStatus returns setup state without returning either secret.
func (s *Store) TOTPStatus(ctx context.Context, userID string, now time.Time) (enabled, pending bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT totp_secret IS NOT NULL,
		totp_pending IS NOT NULL AND totp_pending_until > $1 FROM users WHERE id = $2`, now.Unix(), userID).Scan(&enabled, &pending)
	return enabled, pending, err
}

// TOTPSecret reads only the requested, current factor after password verification.
func (s *Store) TOTPSecret(ctx context.Context, verified User, pending bool, now time.Time) ([]byte, error) {
	var row *sql.Row
	if pending {
		row = s.db.QueryRowContext(ctx, `SELECT totp_pending FROM users WHERE id = $1 AND password_hash = $2
			AND totp_secret IS NULL AND totp_pending_until > $3`, verified.ID, verified.PasswordHash, now.Unix())
	} else {
		row = s.db.QueryRowContext(ctx, `SELECT totp_secret FROM users WHERE id = $1 AND password_hash = $2`, verified.ID, verified.PasswordHash)
	}
	var secret []byte
	if err := row.Scan(&secret); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTOTPState
		}
		return nil, err
	}
	return secret, nil
}

func (s *Store) PrepareTOTP(ctx context.Context, verified User, secret []byte, expires time.Time) error {
	res, err := s.execMetadataWrite(ctx, `UPDATE users SET totp_pending = $1, totp_pending_until = $2
		WHERE id = $3 AND password_hash = $4 AND totp_secret IS NULL`, secret, expires.Unix(), verified.ID, verified.PasswordHash)
	return requireAffectedRow(res, err, ErrTOTPState)
}

func (s *Store) ReserveTOTPAttempt(ctx context.Context, verified User, now time.Time) error {
	const maxAttempts = 5
	cutoff := now.Add(-TOTPAttemptWindow).Unix()
	res, err := s.execMetadataWrite(ctx, `UPDATE users SET
		totp_attempt_count = CASE WHEN totp_attempt_start <= $1 THEN 1 ELSE totp_attempt_count + 1 END,
		totp_attempt_start = CASE WHEN totp_attempt_start <= $1 OR totp_attempt_count = 0 THEN $2 ELSE totp_attempt_start END
		WHERE id = $3 AND password_hash = $4 AND (totp_attempt_start <= $1 OR totp_attempt_count < $5)`,
		cutoff, now.Unix(), verified.ID, verified.PasswordHash, maxAttempts)
	return requireAffectedRow(res, err, ErrTOTPLimit)
}

func (s *Store) EnableTOTP(ctx context.Context, verified User, secret []byte, step int64, now time.Time) error {
	err := s.updateAccountAndRevokeSessions(ctx, now, `UPDATE users SET
		totp_secret = totp_pending, totp_last_step = $1, totp_pending = NULL, totp_pending_until = 0,
		totp_attempt_start = 0, totp_attempt_count = 0
		WHERE id = $2 AND password_hash = $3 AND totp_secret IS NULL AND totp_pending = $4 AND totp_pending_until > $5 RETURNING id`,
		step, verified.ID, verified.PasswordHash, secret, now.Unix())
	if errors.Is(err, ErrUserNotFound) {
		return ErrTOTPState
	}
	return err
}

const clearTOTP = `UPDATE users SET totp_secret = NULL, totp_last_step = -1, totp_pending = NULL,
	totp_pending_until = 0, totp_attempt_start = 0, totp_attempt_count = 0 WHERE `

func (s *Store) DisableTOTP(ctx context.Context, verified User, secret []byte, step int64, now time.Time) error {
	err := s.updateAccountAndRevokeSessions(ctx, now, clearTOTP+`
		id = $1 AND password_hash = $2 AND totp_secret = $3 AND totp_last_step < $4 RETURNING id`,
		verified.ID, verified.PasswordHash, secret, step)
	if errors.Is(err, ErrUserNotFound) {
		return ErrTOTPState
	}
	return err
}

// ClearAccountTOTP consumes the administrator's verified step (if any), clears the
// target's TOTP state, and revokes only the target's sessions in one transaction.
func (s *Store) ClearAccountTOTP(ctx context.Context, actor User, actorTokenHash [sha256.Size]byte, secret []byte, step int64, targetID string, now time.Time) error {
	if actor.ID == targetID {
		return ErrTOTPState
	}
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var actorFactor any
	if len(secret) != 0 {
		actorFactor = secret
	}
	// Recheck the password, factor and browser session in case they changed after verification.
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_last_step = $1
		WHERE id = $2 AND password_hash = $3 AND totp_secret IS NOT DISTINCT FROM $4 AND (totp_secret IS NULL OR totp_last_step < $1)
		AND EXISTS (SELECT 1 FROM access_tokens WHERE user_id = users.id AND token_hash = $5
			AND revoked_at IS NULL AND expires_at > $6)`,
		step, actor.ID, actor.PasswordHash, actorFactor, actorTokenHash[:], formatTime(now))
	if err := requireAffectedRow(res, err, ErrTOTPState); err != nil {
		return err
	}

	err = updateAccountAndRevokeSessionsTx(ctx, tx, now, clearTOTP+`id = $1 AND totp_secret IS NOT NULL RETURNING id`, targetID)
	if errors.Is(err, ErrUserNotFound) {
		// Check in the same transaction to distinguish an already-cleared account
		// from a missing one without ever revoking sessions for a no-op.
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, targetID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrTOTPNotEnabled
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ResetTOTP is used by the stopped-server recovery command holding the data-directory lock.
func (s *Store) ResetTOTP(ctx context.Context, username string, now time.Time) error {
	_, key := CanonicalUsername(username)
	return s.updateAccountAndRevokeSessions(ctx, now, clearTOTP+`username_key = $1 RETURNING id`, s.metadataName(key))
}

// CreateVerifiedTOTPSession consumes the step and persists the session in the same transaction.
func (s *Store) CreateVerifiedTOTPSession(ctx context.Context, verified User, secret []byte, step int64, tokenHash [sha256.Size]byte, device, client string, now, expires time.Time) error {
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_last_step = $1
		WHERE id = $2 AND password_hash = $3 AND totp_secret = $4 AND totp_last_step < $1`,
		step, verified.ID, verified.PasswordHash, secret)
	if err := requireAffectedRow(res, err, ErrTOTPState); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO access_tokens(user_id, token_hash, device_name, created_at, expires_at, client_type, last_seen)
		VALUES ($1, $2, $3, $4, $5, $6, $4)`, verified.ID, tokenHash[:], s.metadataName(device), formatTime(now), formatTime(expires), client); err != nil {
		return err
	}
	return tx.Commit()
}

func requireAffectedRow(result sql.Result, err, notFound error) error {
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return notFound
	}
	return nil
}
