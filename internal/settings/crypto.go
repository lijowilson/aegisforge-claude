// Package settings stores runtime-editable configuration (currently the model
// provider, per-role model ids and the LLM API key) and applies it to the
// model gateway without a restart. Secret values are encrypted with
// AES-256-GCM before they are persisted and are never returned by the API.
package settings

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// KeySize is the required AES-256 key length in bytes.
const KeySize = 32

// ParseEncryptionKey decodes a base64-encoded 32-byte key.
func ParseEncryptionKey(encoded string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, errors.New("encryption key is empty")
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		if key2, err2 := base64.RawStdEncoding.DecodeString(encoded); err2 == nil {
			key = key2
		} else {
			return nil, errors.New("encryption key is not valid base64")
		}
	}
	if len(key) != KeySize {
		return nil, fmt.Errorf("encryption key must decode to exactly %d bytes (got %d)", KeySize, len(key))
	}
	return key, nil
}

// DeriveDevKey derives a deterministic key from the internal secret for
// development when AEGIS_ENCRYPTION_KEY is not configured. Production requires
// an explicit key.
func DeriveDevKey(internalSecret string) []byte {
	sum := sha256.Sum256([]byte("aegisforge-settings-v1:" + internalSecret))
	return sum[:]
}

// Cipher encrypts and authenticates secret setting values.
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher builds an AES-256-GCM cipher from a 32-byte key.
func NewCipher(key []byte) (*Cipher, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("cipher key must be %d bytes", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt returns a random nonce and the authenticated ciphertext.
func (c *Cipher) Encrypt(plaintext []byte) (nonce, ciphertext []byte, err error) {
	nonce = make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, c.aead.Seal(nil, nonce, plaintext, nil), nil
}

// Decrypt verifies and decrypts a ciphertext produced by Encrypt.
func (c *Cipher) Decrypt(nonce, ciphertext []byte) ([]byte, error) {
	if len(nonce) != c.aead.NonceSize() {
		return nil, errors.New("invalid nonce length")
	}
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, errors.New("decryption failed: wrong key or corrupted data")
	}
	return plain, nil
}
