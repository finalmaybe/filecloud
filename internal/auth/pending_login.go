package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

const (
	PendingLoginLifetime    = 5 * time.Minute
	LoginFlowHeader         = "Filecloud-Login-Flow"
	LoginFlowTwoStep        = "two-step"
	SessionPendingCode      = 1004
	pendingLoginPrefix      = "login_"
	maxPendingLogins        = 1024
	maxPendingLoginsPerUser = 4
)

var ErrPendingLogin = errors.New("pending login missing, expired or already used")

type pendingLogin struct {
	mu        sync.Mutex
	user      storage.User
	factor    [sha256.Size]byte
	device    string
	expiresAt time.Time
}

// Pending credentials are process-local, bounded, and never stored as sessions.
type pendingLogins struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]*pendingLogin
}

func pendingLoginKey(namespace, ticket string) [sha256.Size]byte {
	return sha256.Sum256([]byte(namespace + ticket))
}

func (h *handler) beginPendingLogin(user storage.User, secret []byte, device, namespace string, now time.Time) (string, error) {
	var raw [_accessTokenBytes]byte
	if _, err := io.ReadFull(h.config.Random, raw[:]); err != nil {
		return "", err
	}
	ticket := pendingLoginPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	key := pendingLoginKey(namespace, ticket)
	p := &h.pendingLogins
	p.mu.Lock()
	defer p.mu.Unlock()
	var oldestKey [sha256.Size]byte
	var oldest *pendingLogin
	count := 0
	for key, entry := range p.entries {
		if !now.Before(entry.expiresAt) {
			delete(p.entries, key)
			continue
		}
		if entry.user.ID == user.ID {
			count++
			if oldest == nil || entry.expiresAt.Before(oldest.expiresAt) {
				oldest, oldestKey = entry, key
			}
		}
	}
	if p.entries[key] != nil {
		return "", ErrKDFBusy
	}
	// Someone with one account's password must not be able to fill the shared table.
	if count >= maxPendingLoginsPerUser {
		delete(p.entries, oldestKey)
	}
	if len(p.entries) >= maxPendingLogins {
		return "", ErrKDFBusy
	}
	if p.entries == nil {
		p.entries = make(map[[sha256.Size]byte]*pendingLogin)
	}
	p.entries[key] = &pendingLogin{user: user, factor: sha256.Sum256(secret), device: device, expiresAt: now.Add(PendingLoginLifetime)}
	return ticket, nil
}

func (p *pendingLogins) lookup(key [sha256.Size]byte, now time.Time) *pendingLogin {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.entries[key]
	if entry != nil && now.Before(entry.expiresAt) {
		return entry
	}
	delete(p.entries, key)
	return nil
}

func (p *pendingLogins) remove(key [sha256.Size]byte, entry *pendingLogin) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries[key] == entry {
		delete(p.entries, key)
	}
}

func validPendingLogin(ticket string) bool {
	raw, ok := strings.CutPrefix(ticket, pendingLoginPrefix)
	return ok && validAccessToken(raw)
}

func (h *handler) completeLogin(ctx context.Context, ticket, code, namespace string) (Session, error) {
	if !validPendingLogin(ticket) {
		return Session{}, ErrPendingLogin
	}
	key := pendingLoginKey(namespace, ticket)
	entry := h.pendingLogins.lookup(key, h.config.Now())
	if entry == nil {
		return Session{}, ErrPendingLogin
	}
	// Different codes submitted concurrently must not turn a single ticket into two sessions.
	if !entry.mu.TryLock() {
		return Session{}, ErrKDFBusy
	}
	defer entry.mu.Unlock()
	now := h.config.Now().UTC()
	if h.pendingLogins.lookup(key, now) != entry {
		return Session{}, ErrPendingLogin
	}
	secret, err := h.store.TOTPSecret(ctx, entry.user, false, now)
	defer clear(secret)
	if errors.Is(err, storage.ErrTOTPState) || (err == nil && sha256.Sum256(secret) != entry.factor) {
		h.pendingLogins.remove(key, entry)
		return Session{}, ErrPendingLogin
	}
	if err != nil {
		return Session{}, err
	}
	step, err := h.verifyTOTP(ctx, entry.user, secret, code, now)
	if err != nil {
		return Session{}, err
	}
	if h.pendingLogins.lookup(key, h.config.Now()) != entry {
		return Session{}, ErrPendingLogin
	}
	session, err := h.persistSession(ctx, entry.user, secret, step, entry.device, namespace, now, true)
	if err == nil {
		h.pendingLogins.remove(key, entry)
	}
	return session, err
}

func (s *Sessions) StartBrowserLogin(ctx context.Context, name, password, remote string) (Session, string, error) {
	return s.StartBrowserLoginOnDevice(ctx, name, password, remote, "Web")
}

func (s *Sessions) StartBrowserLoginOnDevice(ctx context.Context, name, password, remote, device string) (Session, string, error) {
	return s.core.issue(ctx, createSessionRequest{Username: name, Password: password, DeviceName: device}, remote, browserNamespace, true)
}

func (s *Sessions) CompleteBrowserLogin(ctx context.Context, ticket, code string) (Session, error) {
	return s.core.completeLogin(ctx, ticket, code, browserNamespace)
}

func (s *Sessions) PendingBrowserLogin(ticket string) bool {
	return validPendingLogin(ticket) && s.core.pendingLogins.lookup(pendingLoginKey(browserNamespace, ticket), s.core.config.Now()) != nil
}

func (s *Sessions) CancelBrowserLogin(ticket string) {
	if !validPendingLogin(ticket) {
		return
	}
	key := pendingLoginKey(browserNamespace, ticket)
	entry := s.core.pendingLogins.lookup(key, s.core.config.Now())
	if entry != nil {
		entry.mu.Lock()
		defer entry.mu.Unlock()
		s.core.pendingLogins.remove(key, entry)
	}
}
