package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// WebProfile is the account data needed to render the Web console, without the avatar bytes.
type WebProfile struct {
	Username  string
	Language  WebLanguagePreference
	HasAvatar bool
}

// WebProfile loads the profile for the authenticated user's ID.
func (s *Store) WebProfile(ctx context.Context, userID string) (WebProfile, error) {
	var profile WebProfile
	err := s.db.QueryRowContext(ctx, `SELECT username, web_language_preference, web_avatar_png IS NOT NULL
		FROM users WHERE id = $1`, userID).Scan(&profile.Username, &profile.Language, &profile.HasAvatar)
	if errors.Is(err, sql.ErrNoRows) {
		return WebProfile{}, ErrUserNotFound
	}
	if err != nil {
		return WebProfile{}, fmt.Errorf("read Web profile: %w", err)
	}
	return profile, nil
}

// WebAvatar returns the user's PNG avatar, or nil if none has been uploaded.
func (s *Store) WebAvatar(ctx context.Context, userID string) ([]byte, error) {
	var png []byte
	err := s.db.QueryRowContext(ctx, `SELECT web_avatar_png FROM users WHERE id = $1`, userID).Scan(&png)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read Web avatar: %w", err)
	}
	return png, nil
}

// SetWebAvatar replaces the avatar for the authenticated user's ID. The caller supplies a validated, re-encoded PNG.
func (s *Store) SetWebAvatar(ctx context.Context, userID string, png []byte) error {
	result, err := s.execMetadataWrite(ctx, `UPDATE users SET web_avatar_png = $1 WHERE id = $2`, png, userID)
	if err != nil {
		return fmt.Errorf("set Web avatar: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read Web avatar update result: %w", err)
	}
	if changed == 0 {
		return ErrUserNotFound
	}
	return nil
}
