package domain

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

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
