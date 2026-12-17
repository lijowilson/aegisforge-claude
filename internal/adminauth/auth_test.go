package adminauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestHashToken(t *testing.T) {
	h := HashToken("abc123")
	sum := sha256.Sum256([]byte("abc123"))
	if h != hex.EncodeToString(sum[:]) {
		t.Errorf("HashToken = %s", h)
	}
	if strings.Contains(h, "abc123") {
		t.Error("hash contains the raw token")
	}
	if HashToken("abc123") != h || HashToken("abc124") == h {
		t.Error("hash is not deterministic or collides")
	}
}

func TestNewValidatesConfiguration(t *testing.T) {
	if _, err := New(Options{Username: "", Password: "x"}, nil); err == nil {
		t.Error("empty username accepted")
	}
	if _, err := New(Options{Username: "admin", Password: ""}, nil); err == nil {
		t.Error("empty password accepted")
	}
	if _, err := New(Options{Username: "admin", PasswordHash: "not-a-bcrypt-hash"}, nil); err == nil {
		t.Error("invalid bcrypt hash accepted")
	}
	a, err := New(Options{Username: "admin", Password: "pw", BcryptCost: 4}, nil)
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if bcrypt.CompareHashAndPassword(a.passwordHash, []byte("pw")) != nil {
		t.Error("password not verifiable after hashing")
	}
	if bcrypt.CompareHashAndPassword(a.passwordHash, []byte("wrong")) == nil {
		t.Error("wrong password verified")
	}
}

func TestLoginRejectsWrongCredentialsAndLocksOut(t *testing.T) {
	a, err := New(Options{Username: "admin", Password: "correct-password", BcryptCost: 4, MaxAttempts: 3, Window: time.Minute}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Wrong password.
	if _, _, err := a.Login(ctx, "1.2.3.4", "admin", "nope"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	// Wrong username.
	if _, _, err := a.Login(ctx, "1.2.3.4", "root", "correct-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong username: %v", err)
	}
	// Third failure for this IP+username trips the lockout.
	if _, _, err := a.Login(ctx, "1.2.3.4", "admin", "nope"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("second admin failure: %v", err)
	}
	if _, _, err := a.Login(ctx, "1.2.3.4", "admin", "nope"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("third admin failure: %v", err)
	}
	_, _, err = a.Login(ctx, "1.2.3.4", "admin", "correct-password")
	var rl *RateLimitError
	if !errors.As(err, &rl) || rl.RetryAfter <= 0 {
		t.Fatalf("expected rate limit lockout, got %v", err)
	}
	// Another client key is unaffected by this lockout (until its own failures).
	// Use a fresh authenticator with a store-free failure path to confirm the
	// key includes the client address: a different IP still gets credentials
	// checked (and fails with ErrInvalidCredentials, not RateLimitError).
	if _, _, err := a.Login(ctx, "9.9.9.9", "admin", "nope"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("other IP should not be locked out: %v", err)
	}
	// After the window passes the lockout expires: credentials are evaluated
	// again (wrong password → ErrInvalidCredentials, not RateLimitError).
	a.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if _, _, err := a.Login(ctx, "1.2.3.4", "admin", "nope"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("lockout should have expired: %v", err)
	}
}

func TestAuthenticateRejectsEmptyToken(t *testing.T) {
	a, err := New(Options{Username: "admin", Password: "pw", BcryptCost: 4}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(context.Background(), ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("empty token accepted: %v", err)
	}
	if _, err := a.Authenticate(context.Background(), strings.Repeat("x", 300)); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("oversized token accepted: %v", err)
	}
}
