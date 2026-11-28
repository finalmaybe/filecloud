package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// WebLanguagePreference is an account's Web console language choice, not the resolved locale.
type WebLanguagePreference string

const (
	WebLanguageAuto    WebLanguagePreference = "auto"
	WebLanguageChinese WebLanguagePreference = "zh"
	WebLanguageEnglish WebLanguagePreference = "en"
)

var ErrInvalidWebLanguagePreference = errors.New("invalid Web language preference")

// WebLanguagePreference returns the choice for the authenticated user's ID.
func (s *Store) WebLanguagePreference(ctx context.Context, userID string) (WebLanguagePreference, error) {
	var preference WebLanguagePreference
	err := s.db.QueryRowContext(ctx, `SELECT web_language_preference FROM users WHERE id = ?`, userID).Scan(&preference)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUserNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read Web language preference: %w", err)
	}
	return preference, nil
}

// SetWebLanguagePreference saves a choice for the authenticated user's ID.
func (s *Store) SetWebLanguagePreference(ctx context.Context, userID string, preference WebLanguagePreference) error {
	switch preference {
	case WebLanguageAuto, WebLanguageChinese, WebLanguageEnglish:
	default:
		return ErrInvalidWebLanguagePreference
	}
	result, err := s.db.ExecContext(ctx, `UPDATE users SET web_language_preference = ? WHERE id = ?`, preference, userID)
	if err != nil {
		return fmt.Errorf("set Web language preference: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read Web language preference update result: %w", err)
	}
	if changed == 0 {
		return ErrUserNotFound
	}
	return nil
}
