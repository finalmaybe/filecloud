package auth

import (
	"context"
	"crypto/sha256"

	"github.com/mingming-cn/filecloud/internal/storage"
)

func (s *Sessions) Devices(ctx context.Context, user, token string) ([]storage.DeviceSession, error) {
	return s.core.store.DeviceSessions(ctx, user, sha256.Sum256([]byte(browserNamespace+token)), s.core.config.Now())
}
func (s *Sessions) SignOutDevices(ctx context.Context, user, token string, id int64) error {
	return s.core.store.RevokeOtherSessions(ctx, user, sha256.Sum256([]byte(browserNamespace+token)), id, s.core.config.Now())
}

// Link passwords share the same bounded Argon2 budget as interactive logins.
func (s *Sessions) LinkPassword(secret, hash, remote, key string) (string, error) {
	if len(secret) < 6 || len(secret) > 128 {
		return "", ErrCredentials
	}
	h := s.core
	release, ok := h.config.limiter.tryAcquire(sourceIP(remote), "link:"+key)
	if !ok {
		return "", ErrCredentials
	}
	defer release()
	if hash == "" {
		return HashPassword([]byte(secret), h.config.Params, h.config.Random)
	}
	ok, err := VerifyPassword([]byte(secret), hash, h.config.Params)
	if !ok || err != nil {
		return "", ErrCredentials
	}
	return hash, nil
}
