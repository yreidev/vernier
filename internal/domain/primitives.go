package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ClientTokenPrefix is the standard prefix applied to Vernier downstream API tokens.
const ClientTokenPrefix = "sk-vrn-"

// TaipeiLocation is the canonical UTC+8 timezone shared across notifications and upstream sync.
var TaipeiLocation = time.FixedZone("Asia/Taipei", 8*3600)

// NewID generates a time-ordered UUIDv7 identifier, formatted as `<prefix>_<hex>` when prefix is non-empty.
func NewID(prefix string) string {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	if prefix == "" {
		return id.String()
	}
	return prefix + "_" + strings.ReplaceAll(id.String(), "-", "")
}

// MaskSecret masks a secret keeping up to the first 6 and last 4 runes while ensuring
// short secrets never reveal their full plaintext.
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

// TruncateUTF8Bytes truncates s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func TruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// TruncateRunes truncates s so its output length does not exceed maxRunes runes,
// appending an ellipsis ("…") when truncated and maxRunes >= 2.
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return string(runes[:1])
	}
	return string(runes[:maxRunes-1]) + "…"
}

// HashTokenSHA256 returns the lowercase SHA-256 hex digest of a raw token.
func HashTokenSHA256(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// FormatTokenPrefix returns a non-sensitive display prefix (e.g. "sk-vrn-8f2a...") for a client token.
func FormatTokenPrefix(plain string) string {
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
		return "", "", "", fmt.Errorf("domain: generate client token: %w", err)
	}
	plaintext = ClientTokenPrefix + hex.EncodeToString(buf)
	prefix = FormatTokenPrefix(plaintext)
	hash = HashTokenSHA256(plaintext)
	return plaintext, prefix, hash, nil
}
