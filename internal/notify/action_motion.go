package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	ActionRecheckBalances = "recheck_balances"
	ActionDisableKey      = "disable_key"

	maxActionQueryBytes = 2048
	maxActionTitleRunes = 30
	defaultActionTTL    = 7 * 24 * time.Hour
)

// ValidActionIcons lists the exact 7 Lucide icons shared by SCMax Web & App clients.
var validActionIcons = map[string]struct{}{
	"zap":           {},
	"external-link": {},
	"bell":          {},
	"send":          {},
	"play":          {},
	"check":         {},
	"link":          {},
}

// IsPublicHTTPSURL validates that raw is an HTTPS URL pointing to a public host/IP
// (blocking localhost, *.local, *.internal, private RFC1918/ULA, loopback, link-local).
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
		// Reject RFC 6598 CGNAT (100.64.0.0/10) as non-public.
		cgnatPrefix := netip.MustParsePrefix("100.64.0.0/10")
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

// ActionButtonOptions specifies parameters for constructing a signed sccall:// ActionMotion button.
type ActionButtonOptions struct {
	Label       string
	ConfirmText string
	Style       string // primary | default | danger
	Icon        string // one of validActionIcons
	Action      string
	TargetID    string
	TTL         time.Duration
	Now         time.Time
}

// BuildActionButton creates an SCMax-compliant sccall:// button pointing at `<consoleHost>/api/scmax/action`.
func BuildActionButton(consoleURL string, hmacSecret []byte, opts ActionButtonOptions) (ActionButton, bool) {
	u, ok := IsPublicHTTPSURL(consoleURL)
	if !ok || len(hmacSecret) == 0 || strings.TrimSpace(opts.Label) == "" || strings.TrimSpace(opts.Action) == "" {
		return ActionButton{}, false
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = defaultActionTTL
	}
	exp := now.Add(ttl).Unix()
	sig := signActionPayload(hmacSecret, opts.Action, opts.TargetID, exp)

	icon := strings.TrimSpace(opts.Icon)
	if _, valid := validActionIcons[icon]; !valid {
		icon = "zap"
	}
	style := strings.TrimSpace(opts.Style)
	switch style {
	case "primary", "danger", "default":
	default:
		style = "primary"
	}
	confirmTitle := truncateRunes(strings.TrimSpace(spaceRe.ReplaceAllString(opts.ConfirmText, " ")), maxActionTitleRunes)
	if confirmTitle == "" {
		confirmTitle = truncateRunes(opts.Label, maxActionTitleRunes)
	}

	basePath := strings.TrimRight(u.Path, "/")
	q := url.Values{}
	q.Set("action", opts.Action)
	if opts.TargetID != "" {
		q.Set("target", opts.TargetID)
	}
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("sig", sig)
	q.Set("sc.button", "1")
	q.Set("sc.style", style)
	q.Set("sc.icon", icon)
	q.Set("sc.title", confirmTitle)

	encodedQuery := q.Encode()
	if len(encodedQuery) > maxActionQueryBytes {
		return ActionButton{}, false
	}

	href := fmt.Sprintf("sccall://%s%s/api/scmax/action?%s", u.Host, basePath, encodedQuery)
	return ActionButton{
		Label: strings.TrimSpace(opts.Label),
		Href:  href,
	}, true
}

// VerifyActionRequest checks signature & expiration of an incoming SCMax sccall:// HTTPS POST request.
func VerifyActionRequest(hmacSecret []byte, q url.Values, now time.Time) (action string, targetID string, err error) {
	if len(hmacSecret) == 0 {
		return "", "", errors.New("action secret not configured")
	}
	action = strings.TrimSpace(q.Get("action"))
	targetID = strings.TrimSpace(q.Get("target"))
	expStr := strings.TrimSpace(q.Get("exp"))
	sig := strings.TrimSpace(q.Get("sig"))
	if action == "" || expStr == "" || sig == "" {
		return "", "", errors.New("missing action parameters")
	}
	expUnix, parseErr := strconv.ParseInt(expStr, 10, 64)
	if parseErr != nil {
		return "", "", errors.New("invalid expiration")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if now.Unix() > expUnix {
		return "", "", errors.New("action link expired")
	}
	expected := signActionPayload(hmacSecret, action, targetID, expUnix)
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return "", "", errors.New("invalid action signature")
	}
	return action, targetID, nil
}

func signActionPayload(secret []byte, action, targetID string, exp int64) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(action))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(targetID))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(strconv.FormatInt(exp, 10)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
