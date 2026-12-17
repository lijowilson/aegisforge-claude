package policy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TokenPrefix identifies AegisForge capability tokens.
const TokenPrefix = "afc1"

// ErrTokenInvalid is returned for any malformed, tampered, or expired token.
var ErrTokenInvalid = errors.New("capability token invalid")

// Claims are the signed contents of a capability token. The Python runtime
// treats the token as opaque; the Go control plane binds each token to one
// run, one agent role, and a short expiry.
type Claims struct {
	RunID   string `json:"rid"`
	Role    string `json:"role"`
	Nonce   string `json:"nonce"`
	Expires int64  `json:"exp"`
}

// TokenManager mints and verifies HMAC-SHA256 capability tokens.
type TokenManager struct {
	secret []byte
	now    func() time.Time
}

// NewTokenManager builds a manager from a shared secret.
func NewTokenManager(secret string) *TokenManager {
	return &TokenManager{secret: []byte(secret), now: time.Now}
}

func (m *TokenManager) sign(payload string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(TokenPrefix + "." + payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Mint creates a token for (runID, role) valid for ttl. It returns the opaque
// token, the nonce that must be stored for revocation, and the expiry time.
func (m *TokenManager) Mint(runID, role string, ttl time.Duration) (token, nonce string, expiresAt time.Time, err error) {
	if runID == "" || role == "" {
		return "", "", time.Time{}, errors.New("run id and role are required")
	}
	var n [16]byte
	if _, err := rand.Read(n[:]); err != nil {
		return "", "", time.Time{}, err
	}
	nonce = hex.EncodeToString(n[:])
	expiresAt = m.now().Add(ttl).UTC().Truncate(time.Second)
	raw, err := json.Marshal(Claims{RunID: runID, Role: role, Nonce: nonce, Expires: expiresAt.Unix()})
	if err != nil {
		return "", "", time.Time{}, err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return TokenPrefix + "." + payload + "." + m.sign(payload), nonce, expiresAt, nil
}

// Verify checks the token's signature and expiry and returns its claims.
// Revocation and run-state checks are done by the store.
func (m *TokenManager) Verify(token string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != TokenPrefix {
		return Claims{}, fmt.Errorf("%w: malformed", ErrTokenInvalid)
	}
	want := m.sign(parts[1])
	if !hmac.Equal([]byte(want), []byte(parts[2])) {
		return Claims{}, fmt.Errorf("%w: bad signature", ErrTokenInvalid)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, fmt.Errorf("%w: bad payload", ErrTokenInvalid)
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return Claims{}, fmt.Errorf("%w: bad payload", ErrTokenInvalid)
	}
	if c.RunID == "" || c.Role == "" || c.Nonce == "" {
		return Claims{}, fmt.Errorf("%w: missing claims", ErrTokenInvalid)
	}
	if m.now().Unix() >= c.Expires {
		return Claims{}, fmt.Errorf("%w: expired", ErrTokenInvalid)
	}
	return c, nil
}
