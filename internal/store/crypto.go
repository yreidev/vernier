package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
)

const (
	aes256KeySize     = 32
	clientTokenPrefix = "sk-vrn-"
)

// Cipher performs AES-256-GCM encryption and decryption for upstream credentials (INV-STORE-01).
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher creates an AES-256-GCM Cipher from a 32-byte master key.
func NewCipher(masterKey []byte) (*Cipher, error) {
	if len(masterKey) != aes256KeySize {
		return nil, fmt.Errorf("store: master key must be %d bytes, got %d", aes256KeySize, len(masterKey))
	}
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return nil, fmt.Errorf("store: init aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("store: init aes-gcm: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt encrypts plaintext with AES-256-GCM using a fresh random nonce and returns base64(nonce || ciphertext).
func (c *Cipher) Encrypt(plaintext string) (string, error) {
	if c == nil || c.aead == nil {
		return "", errors.New("store: cipher not initialized")
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("store: generate gcm nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt decodes base64(nonce || ciphertext) and decrypts it with AES-256-GCM.
func (c *Cipher) Decrypt(encoded string) (string, error) {
	if c == nil || c.aead == nil {
		return "", errors.New("store: cipher not initialized")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("store: decode ciphertext base64: %w", err)
	}
	nonceSize := c.aead.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("store: ciphertext shorter than gcm nonce")
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("store: decrypt aes-gcm: %w", err)
	}
	return string(plain), nil
}

// MaskSecret masks a secret keeping up to the first 6 and last 4 characters (INV-STORE-01),
// while guaranteeing short secrets never reveal their full plaintext.
func MaskSecret(plain string) string {
	r := []rune(plain)
	n := len(r)
	switch {
	case n == 0:
		return ""
	case n <= 4:
		return "****"
	case n <= 8:
		return string(r[:1]) + "..." + string(r[n-1:])
	case n <= 10:
		return string(r[:2]) + "..." + string(r[n-2:])
	default:
		return string(r[:6]) + "..." + string(r[n-4:])
	}
}

// HashToken computes the lowercase SHA-256 hex digest of a raw client token.
func HashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// TokenPrefix returns a non-sensitive display prefix (e.g. "sk-vrn-8f2a...") for a client token.
func TokenPrefix(plain string) string {
	r := []rune(plain)
	if len(r) == 0 {
		return ""
	}
	if len(r) <= 12 {
		return MaskSecret(plain)
	}
	return string(r[:12]) + "..."
}

// GenerateClientToken creates a cryptographically random client access token along with its display prefix and SHA-256 hash.
func GenerateClientToken() (plaintext, prefix, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = io.ReadFull(rand.Reader, buf); err != nil {
		return "", "", "", fmt.Errorf("store: generate client token: %w", err)
	}
	plaintext = clientTokenPrefix + hex.EncodeToString(buf)
	prefix = TokenPrefix(plaintext)
	hash = HashToken(plaintext)
	return plaintext, prefix, hash, nil
}

// NewID generates a time-ordered UUIDv7 identifier with an optional prefix (e.g. "grp", "up", "uk", "ck", "req").
func NewID(prefix string) string {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	if prefix == "" {
		return id.String()
	}
	return prefix + "_" + id.String()
}
