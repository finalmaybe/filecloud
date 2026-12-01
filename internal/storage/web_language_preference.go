package storage

import (
	"context"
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
	profile, err := s.WebProfile(ctx, userID)
	return profile.Language, err
}

// SetWebLanguagePreference saves a choice for the authenticated user's ID.
func (s *Store) SetWebLanguagePreference(ctx context.Context, userID string, preference WebLanguagePreference) error {
	switch preference {
	case WebLanguageAuto, WebLanguageChinese, WebLanguageEnglish:
	default:
		return ErrInvalidWebLanguagePreference
	}
	result, err := s.execMetadataWrite(ctx, `UPDATE users SET web_language_preference = $1 WHERE id = $2`, preference, userID)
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
