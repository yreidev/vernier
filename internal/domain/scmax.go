package domain

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

const (
	SCMaxTagMaxRunes  = 32
	SCMaxTagsMaxCount = 10
)

var (
	// Strictly enforces scx-<numeric uid>-<base62 key> per ServerChan Max specification.
	scMaxSendKeyRe = regexp.MustCompile(`^scx-(\d+)-([A-Za-z0-9]{16,64})$`)
	scMaxSpaceRe   = regexp.MustCompile(`[\p{Cc}\s]+`)
	cgnatPrefix    = netip.MustParsePrefix("100.64.0.0/10")
)

// ParseServerChanSendKey validates a ServerChan Max SendKey (`scx-<uid>-<key>`) and returns
// its numeric UID and canonical exclusive base URL (`https://<uid>.max.ft07.com`).
func ParseServerChanSendKey(raw string) (uid string, defaultBase string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("serverchan_max: SendKey 不能为空")
	}
	m := scMaxSendKeyRe.FindStringSubmatch(trimmed)
	if len(m) != 3 {
		return "", "", errors.New("serverchan_max: SendKey 必须符合 scx-<数字UID>-<16~64位字符>（前缀 scx- 区分大小写）")
	}
	if strings.TrimLeft(m[1], "0") == "" {
		return "", "", errors.New("serverchan_max: SendKey 中的 UID 必须为正整数")
	}
	return m[1], "https://" + m[1] + ".max.ft07.com", nil
}

// NormalizeNotificationTags cleans control characters, deduplicates, truncates (<=32 runes),
// and caps tags at 10 items.
func NormalizeNotificationTags(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		tag := strings.TrimSpace(scMaxSpaceRe.ReplaceAllString(item, " "))
		if tag == "" {
			continue
		}
		if runes := []rune(tag); len(runes) > SCMaxTagMaxRunes {
			tag = string(runes[:SCMaxTagMaxRunes])
		}
		if _, exists := seen[tag]; exists {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	if len(out) > SCMaxTagsMaxCount {
		return nil, fmt.Errorf("serverchan_max: 最多配置 %d 个标签", SCMaxTagsMaxCount)
	}
	return out, nil
}

// IsPublicHTTPSURL validates that raw is an HTTPS URL pointing to a public host/IP
// (blocking localhost, *.local, *.internal, private RFC1918/ULA, loopback, link-local, CGNAT).
func IsPublicHTTPSURL(raw string) (*url.URL, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return nil, false
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "" {
		return nil, false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return nil, false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
			return nil, false
		}
		if cgnatPrefix.Contains(ip) {
			return nil, false
		}
		return u, true
	}
	// Require a dotted domain name for non-IP hosts (avoid single-label Docker service names).
	if !strings.Contains(host, ".") {
		return nil, false
	}
	return u, true
}
