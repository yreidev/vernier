package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMaskSecret(t *testing.T) {
	for _, sample := range []string{"a", "ab", "abcd", "abcde", "12345678", "1234567890", "sk-1234567890"} {
		if masked := MaskSecret(sample); masked == sample {
			t.Fatalf("MaskSecret(%q) leaked plaintext: %q", sample, masked)
		}
	}
	if got := MaskSecret(""); got != "" {
		t.Fatalf("MaskSecret(\"\") = %q, want empty", got)
	}
	if got := MaskSecret("sk-ant-1234567899zz"); got != "sk-ant...99zz" {
		t.Fatalf("MaskSecret long = %q, want %q", got, "sk-ant...99zz")
	}
}

func TestTruncateHelpers(t *testing.T) {
	if got := TruncateUTF8Bytes("你好世界", 5); !utf8.ValidString(got) || len(got) > 5 {
		t.Fatalf("TruncateUTF8Bytes invalid utf-8 or too long: %q (len=%d)", got, len(got))
	}
	if got := TruncateUTF8Bytes("abc", 0); got != "" {
		t.Fatalf("TruncateUTF8Bytes maxBytes=0 got %q, want empty", got)
	}

	got := TruncateRunes("你好世界abc", 4)
	if len([]rune(got)) != 4 || !strings.HasSuffix(got, "…") {
		t.Fatalf("TruncateRunes = %q, want 4 runes ending in ellipsis", got)
	}
	if unchanged := TruncateRunes("你好", 4); unchanged != "你好" {
		t.Fatalf("TruncateRunes unchanged = %q, want %q", unchanged, "你好")
	}
}

func TestNewID(t *testing.T) {
	id := NewID("up")
	if !strings.HasPrefix(id, "up_") || strings.Contains(id, "-") {
		t.Fatalf("unexpected prefixed ID format: %q", id)
	}
	bare := NewID("")
	if bare == "" || strings.HasPrefix(bare, "_") {
		t.Fatalf("unexpected bare ID format: %q", bare)
	}
}

func TestParseServerChanSendKeyAndTags(t *testing.T) {
	uid, base, err := ParseServerChanSendKey("scx-42098-AbCdEf1234567890")
	if err != nil {
		t.Fatalf("ParseServerChanSendKey valid error: %v", err)
	}
	if uid != "42098" || base != "https://42098.max.ft07.com" {
		t.Fatalf("unexpected ParseServerChanSendKey output: uid=%q base=%q", uid, base)
	}

	for _, bad := range []string{"", "SCX-42-AbCdEf1234567890", "sct-42-abc", "scx-000-AbCdEf1234567890", "scx-12-short"} {
		if _, _, err := ParseServerChanSendKey(bad); err == nil {
			t.Fatalf("expected ParseServerChanSendKey error for %q", bad)
		}
	}

	tags, err := NormalizeNotificationTags([]string{"  Vernier ", "Vernier", strings.Repeat("字", 40)})
	if err != nil {
		t.Fatalf("NormalizeNotificationTags unexpected error: %v", err)
	}
	if len(tags) != 2 || len([]rune(tags[1])) != 32 {
		t.Fatalf("unexpected normalized tags: %+v", tags)
	}
}

func TestIsPublicHTTPSURL(t *testing.T) {
	for _, bad := range []string{
		"http://vernier.example.com",
		"https://localhost:8080",
		"https://vernier.local",
		"https://127.0.0.1",
		"https://10.0.0.5",
		"https://192.168.1.10",
		"https://172.18.0.14",
		"https://100.64.1.2",
		"https://vernier",
	} {
		if _, ok := IsPublicHTTPSURL(bad); ok {
			t.Fatalf("expected IsPublicHTTPSURL to reject %q", bad)
		}
	}
	if u, ok := IsPublicHTTPSURL("https://vernier.example.com/ops"); !ok || u.Host != "vernier.example.com" {
		t.Fatalf("expected valid public HTTPS URL, got ok=%v u=%v", ok, u)
	}
}

func TestGenerateClientTokenAndHash(t *testing.T) {
	plain, prefix, hash, err := GenerateClientToken()
	if err != nil {
		t.Fatalf("GenerateClientToken error: %v", err)
	}
	if !strings.HasPrefix(plain, ClientTokenPrefix) {
		t.Fatalf("plain = %q, want prefix %q", plain, ClientTokenPrefix)
	}
	if prefix != FormatTokenPrefix(plain) || len(prefix) > 16 {
		t.Fatalf("unexpected prefix %q", prefix)
	}
	if hash != HashTokenSHA256(plain) || len(hash) != 64 {
		t.Fatalf("unexpected sha256 hash %q", hash)
	}
}
