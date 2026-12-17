// Package adminauth implements authentication for the AegisForge admin
// console: bcrypt password verification, opaque random session tokens stored
// only as SHA-256 hashes, per-session CSRF tokens, sliding idle expiry and an
// in-memory login rate limiter / lockout.
package adminauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/lijowilson/aegisforge-claude/internal/store"
)

// CookieName is the session cookie name.
const CookieName = "aegis_session"

// ErrInvalidCredentials is returned for unknown users, wrong passwords, and
// invalid/expired/revoked sessions. Callers must not distinguish the cases.
var ErrInvalidCredentials = errors.New("invalid credentials")

// RateLimitError signals a locked-out login attempt.
type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("too many failed login attempts; retry after %s", e.RetryAfter.Round(time.Second))
}

// Session is the authenticated result of Login or Authenticate.
type Session struct {
	Username  string    `json:"username"`
	CSRFToken string    `json:"csrf_token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Options configures the Authenticator.
type Options struct {
	Username     string
	Password     string // plaintext, hashed at startup when PasswordHash is empty
	PasswordHash string // bcrypt hash (preferred in production)
	SessionTTL   time.Duration
	IdleTimeout  time.Duration
	MaxAttempts  int
	Window       time.Duration
	BcryptCost   int // defaults to 12; tests may lower it
}

type attemptState struct {
	failures     int
	windowStart  time.Time
	blockedUntil time.Time
}

// Authenticator verifies admin credentials and manages sessions.
type Authenticator struct {
	username     string
	passwordHash []byte
	sessions     *store.Store
	sessionTTL   time.Duration
	idleTimeout  time.Duration
	maxAttempts  int
	window       time.Duration
	now          func() time.Time

	mu       sync.Mutex
	attempts map[string]*attemptState
}

// New builds an Authenticator, hashing Options.Password when no pre-computed
// bcrypt hash is supplied.
func New(opts Options, st *store.Store) (*Authenticator, error) {
	if opts.Username == "" {
		return nil, errors.New("admin username is empty")
	}
	var hash []byte
	if opts.PasswordHash != "" {
		if _, err := bcrypt.Cost([]byte(opts.PasswordHash)); err != nil {
			return nil, errors.New("admin password hash is not a valid bcrypt hash")
		}
		hash = []byte(opts.PasswordHash)
	} else {
		if opts.Password == "" {
			return nil, errors.New("admin password is not configured")
		}
		cost := opts.BcryptCost
		if cost <= 0 {
			cost = 12
		}
		h, err := bcrypt.GenerateFromPassword([]byte(opts.Password), cost)
		if err != nil {
			return nil, fmt.Errorf("hash admin password: %w", err)
		}
		hash = h
	}
	ttl := opts.SessionTTL
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	idle := opts.IdleTimeout
	if idle <= 0 {
		idle = 30 * time.Minute
	}
	window := opts.Window
	if window <= 0 {
		window = 15 * time.Minute
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	return &Authenticator{
		username: opts.Username, passwordHash: hash, sessions: st,
		sessionTTL: ttl, idleTimeout: idle, maxAttempts: maxAttempts, window: window,
		now: time.Now, attempts: map[string]*attemptState{},
	}, nil
}

func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// HashToken returns the hex SHA-256 of a session token, which is all that is
// persisted.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (a *Authenticator) rateLimited(key string) *RateLimitError {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, ok := a.attempts[key]
	if !ok {
		return nil
	}
	now := a.now()
	if now.Before(st.blockedUntil) {
		return &RateLimitError{RetryAfter: st.blockedUntil.Sub(now)}
	}
	if now.Sub(st.windowStart) > a.window {
		delete(a.attempts, key)
	}
	return nil
}

func (a *Authenticator) recordFailure(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	st, ok := a.attempts[key]
	if !ok || now.Sub(st.windowStart) > a.window {
		st = &attemptState{windowStart: now}
		a.attempts[key] = st
	}
	st.failures++
	if st.failures >= a.maxAttempts {
		st.blockedUntil = now.Add(a.window)
	}
	// Bound memory for an endpoint exposed to the network.
	if len(a.attempts) > 10_000 {
		for k, v := range a.attempts {
			if now.Sub(v.windowStart) > a.window && now.After(v.blockedUntil) {
				delete(a.attempts, k)
			}
		}
	}
}

func (a *Authenticator) resetFailures(key string) {
	a.mu.Lock()
	delete(a.attempts, key)
	a.mu.Unlock()
}

// Login verifies the credentials and issues a new session. It returns the
// session metadata and the raw cookie token (never stored in plaintext).
func (a *Authenticator) Login(ctx context.Context, clientKey, username, password string) (Session, string, error) {
	key := clientKey + "|" + username
	if rl := a.rateLimited(key); rl != nil {
		return Session{}, "", rl
	}
	userOK := subtle.ConstantTimeCompare([]byte(username), []byte(a.username)) == 1
	// Always run bcrypt so unknown usernames take the same time as bad passwords.
	passOK := bcrypt.CompareHashAndPassword(a.passwordHash, []byte(password)) == nil
	if !userOK || !passOK {
		a.recordFailure(key)
		return Session{}, "", ErrInvalidCredentials
	}
	a.resetFailures(key)

	token, err := randomToken()
	if err != nil {
		return Session{}, "", err
	}
	csrf, err := randomToken()
	if err != nil {
		return Session{}, "", err
	}
	now := a.now()
	row := store.AdminSession{
		TokenHash: HashToken(token), Username: a.username, CSRFToken: csrf,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(a.sessionTTL),
	}
	if err := a.sessions.CreateAdminSession(ctx, row); err != nil {
		return Session{}, "", err
	}
	return Session{Username: a.username, CSRFToken: csrf, ExpiresAt: row.ExpiresAt}, token, nil
}

// Authenticate validates a session cookie token, sliding the idle deadline
// forward (at most once every 30 seconds of database writes).
func (a *Authenticator) Authenticate(ctx context.Context, token string) (*Session, error) {
	if token == "" || len(token) > 256 {
		return nil, ErrInvalidCredentials
	}
	hash := HashToken(token)
	row, err := a.sessions.GetAdminSession(ctx, hash)
	if err != nil {
		return nil, err
	}
	if row == nil || row.RevokedAt != nil {
		return nil, ErrInvalidCredentials
	}
	now := a.now()
	if !now.Before(row.ExpiresAt) || now.Sub(row.LastSeenAt) > a.idleTimeout {
		return nil, ErrInvalidCredentials
	}
	if now.Sub(row.LastSeenAt) > 30*time.Second {
		_ = a.sessions.TouchAdminSession(ctx, hash, now)
	}
	return &Session{Username: row.Username, CSRFToken: row.CSRFToken, ExpiresAt: row.ExpiresAt}, nil
}

// Logout revokes a session. Unknown tokens are ignored.
func (a *Authenticator) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	return a.sessions.RevokeAdminSession(ctx, HashToken(token))
}

// Cleanup removes long-expired and revoked sessions.
func (a *Authenticator) Cleanup(ctx context.Context) error {
	_, err := a.sessions.DeleteExpiredAdminSessions(ctx)
	return err
}
