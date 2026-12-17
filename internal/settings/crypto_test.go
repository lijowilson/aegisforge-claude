package settings

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func testKey() []byte {
	return DeriveDevKey("unit-test-secret")
}

func TestParseEncryptionKey(t *testing.T) {
	raw := make([]byte, KeySize)
	for i := range raw {
		raw[i] = byte(i)
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	key, err := ParseEncryptionKey(encoded)
	if err != nil || !bytes.Equal(key, raw) {
		t.Fatalf("ParseEncryptionKey valid: %v %v", key, err)
	}
	if _, err := ParseEncryptionKey(""); err == nil {
		t.Error("empty key accepted")
	}
	if _, err := ParseEncryptionKey("not-base64!!!"); err == nil {
		t.Error("invalid base64 accepted")
	}
	short := base64.StdEncoding.EncodeToString([]byte("too-short"))
	if _, err := ParseEncryptionKey(short); err == nil {
		t.Error("short key accepted")
	}
}

func TestCipherRoundTripAndTampering(t *testing.T) {
	c, err := NewCipher(testKey())
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("sk-or-v1-super-secret-api-key")
	n1, ct1, err := c.Encrypt(secret)
	if err != nil {
		t.Fatal(err)
	}
	n2, ct2, err := c.Encrypt(secret)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(n1, n2) || bytes.Equal(ct1, ct2) {
		t.Error("encryption must use a fresh random nonce each time")
	}
	plain, err := c.Decrypt(n1, ct1)
	if err != nil || !bytes.Equal(plain, secret) {
		t.Fatalf("decrypt round trip failed: %q %v", plain, err)
	}
	// Wrong key cannot decrypt.
	other, _ := NewCipher(DeriveDevKey("another-secret"))
	if _, err := other.Decrypt(n1, ct1); err == nil {
		t.Error("decryption with the wrong key succeeded")
	}
	// Tampered ciphertext fails authentication.
	tampered := append([]byte{}, ct1...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := c.Decrypt(n1, tampered); err == nil {
		t.Error("tampered ciphertext accepted")
	}
	// Truncated/corrupt nonce fails cleanly.
	if _, err := c.Decrypt([]byte{1, 2, 3}, ct1); err == nil {
		t.Error("bad nonce accepted")
	}
	if _, err := NewCipher([]byte("short")); err == nil {
		t.Error("cipher accepted a short key")
	}
}

func TestDeriveDevKeyDeterministic(t *testing.T) {
	a := DeriveDevKey("same")
	b := DeriveDevKey("same")
	c := DeriveDevKey("different")
	if !bytes.Equal(a, b) {
		t.Error("derived key not deterministic")
	}
	if bytes.Equal(a, c) {
		t.Error("different secrets produced the same key")
	}
	if len(a) != KeySize {
		t.Errorf("derived key length = %d, want %d", len(a), KeySize)
	}
}
