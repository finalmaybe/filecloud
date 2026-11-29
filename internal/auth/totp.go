package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

const (
	SessionTOTPCode        = 1003
	SessionTOTPLimitedCode = 4002
	_totpSetupLifetime     = 10 * time.Minute
	_totpPeriodSeconds     = 30
)

var ErrTOTPCode = errors.New("authenticator code missing, invalid, expired, or already used")

// totpCode implements RFC 6238 with HMAC-SHA1 and six decimal digits.
func totpCode(secret []byte, step int64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(counter[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 0x0f
	value := binary.BigEndian.Uint32(digest[offset:]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1000000)
}

func totpStep(secret []byte, code string, now time.Time) (int64, error) {
	if len(code) == 6 {
		step := now.Unix() / _totpPeriodSeconds
		// Prefer the highest matching step if neighboring codes happen to collide.
		for candidate := step + 1; candidate >= max(step-1, 0); candidate-- {
			if hmac.Equal([]byte(totpCode(secret, candidate)), []byte(code)) {
				return candidate, nil
			}
		}
	}
	return 0, ErrTOTPCode
}

func (s *Sessions) TOTPStatus(ctx context.Context, userID string) (enabled, pending bool, err error) {
	return s.core.store.TOTPStatus(ctx, userID, s.core.config.Now())
}

// PrepareTOTP returns a new manual setup key only in response to password verification.
func (s *Sessions) PrepareTOTP(ctx context.Context, userID, password, remote string) (string, error) {
	user, release, err := s.core.verifyCurrentPassword(ctx, userID, password, remote)
	if err != nil {
		return "", err
	}
	defer release()
	var secret [20]byte
	if _, err := io.ReadFull(s.core.config.Random, secret[:]); err != nil {
		return "", err
	}
	defer clear(secret[:])
	if err := s.core.store.PrepareTOTP(ctx, user, secret[:], s.core.config.Now().Add(_totpSetupLifetime)); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret[:]), nil
}

// ChangeTOTP re-verifies the password and proves possession of the pending or active factor.
func (s *Sessions) ChangeTOTP(ctx context.Context, userID, password, code, remote string, enable bool) error {
	h := s.core
	user, release, err := h.verifyCurrentPassword(ctx, userID, password, remote)
	if err != nil {
		return err
	}
	defer release()
	now := h.config.Now().UTC()
	secret, err := h.store.TOTPSecret(ctx, user, enable, now)
	if err != nil {
		return err
	}
	if len(secret) == 0 {
		return storage.ErrTOTPState
	}
	defer clear(secret)
	step, err := h.verifyTOTP(ctx, user, secret, code, now)
	if err != nil {
		return err
	}
	if enable {
		return h.store.EnableTOTP(ctx, user, secret, step, now)
	}
	err = h.store.DisableTOTP(ctx, user, secret, step, now)
	if errors.Is(err, storage.ErrTOTPState) {
		return ErrTOTPCode
	}
	return err
}

// ClearAccountTOTP reauthenticates a browser session without issuing a new session.
// The caller must authorize the actor as an administrator.
func (s *Sessions) ClearAccountTOTP(ctx context.Context, actorID, token, targetID, password, code, remote string) error {
	if !validAccessToken(token) {
		return storage.ErrSessionNotFound
	}
	h := s.core
	actor, release, err := h.verifyCurrentPassword(ctx, actorID, password, remote)
	if errors.Is(err, storage.ErrUserNotFound) {
		return storage.ErrSessionNotFound
	}
	if err != nil {
		return err
	}
	defer release()
	now := h.config.Now().UTC()
	secret, err := h.store.TOTPSecret(ctx, actor, false, now)
	if err != nil {
		return err
	}
	defer clear(secret)
	step := int64(-1)
	if len(secret) != 0 {
		step, err = h.verifyTOTP(ctx, actor, secret, code, now)
		if err != nil {
			return err
		}
	}
	err = h.store.ClearAccountTOTP(ctx, actor, sha256.Sum256([]byte(browserNamespace+token)), secret, step, targetID, now)
	if len(secret) != 0 && errors.Is(err, storage.ErrTOTPState) {
		return ErrTOTPCode
	}
	return err
}

func (h *handler) verifyTOTP(ctx context.Context, user storage.User, secret []byte, code string, now time.Time) (int64, error) {
	if code == "" {
		return 0, ErrTOTPCode
	}
	if err := h.store.ReserveTOTPAttempt(ctx, user, now); err != nil {
		return 0, err
	}
	return totpStep(secret, code, now)
}
