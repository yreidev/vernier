package executor

import (
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	maxForensicsErrorBodyBytes = 16 * 1024
	forensicsRedactedToken     = "[REDACTED]"
)

type cachedRegex struct {
	re  *regexp.Regexp
	err error
}

var (
	errorRuleRegexCache sync.Map // map[string]cachedRegex

	forensicsSKPattern     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	forensicsAIzaPattern   = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{16,}`)
	forensicsBearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._-]{12,}`)
)

func compileCachedRegex(expr string) (*regexp.Regexp, error) {
	if v, ok := errorRuleRegexCache.Load(expr); ok {
		entry := v.(cachedRegex)
		return entry.re, entry.err
	}
	re, err := regexp.Compile(expr)
	errorRuleRegexCache.Store(expr, cachedRegex{re: re, err: err})
	return re, err
}

// MatchErrorRule evaluates enabled custom ErrorRules sorted by Priority DESC.
// It supports optional protocol/upstream scopes, status code matching, and either
// case-insensitive substring matching or cached /regex/ patterns against msg/body.
func MatchErrorRule(
	rules []domain.ErrorRule,
	proto domain.Protocol,
	upstreamID string,
	statusCode int,
	body []byte,
	msg string,
) (*domain.ErrorRule, bool) {
	if len(rules) == 0 {
		return nil, false
	}

	enabled := make([]domain.ErrorRule, 0, len(rules))
	for _, r := range rules {
		if r.Enabled {
			enabled = append(enabled, r)
		}
	}
	if len(enabled) == 0 {
		return nil, false
	}

	sort.SliceStable(enabled, func(i, j int) bool {
		return enabled[i].Priority > enabled[j].Priority
	})

	combined := msg
	if len(body) > 0 {
		if combined != "" {
			combined += "\n" + string(body)
		} else {
			combined = string(body)
		}
	}
	combinedLower := strings.ToLower(combined)

	for i := range enabled {
		rule := enabled[i]
		if rule.ScopeProtocol != "" && rule.ScopeProtocol != proto {
			continue
		}
		if scopeUp := strings.TrimSpace(rule.ScopeUpstreamID); scopeUp != "" && scopeUp != upstreamID {
			continue
		}
		if len(rule.StatusCodes) > 0 && !containsStatusCode(rule.StatusCodes, statusCode) {
			continue
		}
		if pat := strings.TrimSpace(rule.KeywordPattern); pat != "" {
			if len(pat) >= 2 && strings.HasPrefix(pat, "/") && strings.HasSuffix(pat, "/") {
				re, err := compileCachedRegex(pat[1 : len(pat)-1])
				if err != nil || re == nil || !re.MatchString(combined) {
					continue
				}
			} else if !strings.Contains(combinedLower, strings.ToLower(pat)) {
				continue
			}
		}

		matched := rule
		return &matched, true
	}

	return nil, false
}

func containsStatusCode(codes []int, target int) bool {
	for _, c := range codes {
		if c == target {
			return true
		}
	}
	return false
}

// BuildAttemptForensics constructs a redacted diagnostic snapshot for a failed attempt:
//   - scrubs credential query parameters from targetURL
//   - redacts sensitive request headers (Authorization, x-api-key, x-goog-api-key, Cookie, etc.)
//   - captures key tracing response headers (x-request-id, request-id, cf-ray, retry-after, content-type, x-ratelimit-*)
//   - redacts echoed API secrets (sk-..., AIza..., Bearer ...) and truncates rawErrBody to 16 KB
func BuildAttemptForensics(targetURL string, reqHdr, respHdr http.Header, rawErrBody []byte) *domain.AttemptForensics {
	cleanURL := sanitizeTargetURL(targetURL)
	reqMap := sanitizeRequestHeaders(reqHdr)
	respMap := extractTracingResponseHeaders(respHdr)
	cleanBody := sanitizeAndCapErrorBody(rawErrBody, maxForensicsErrorBodyBytes)

	if cleanURL == "" && len(reqMap) == 0 && len(respMap) == 0 && cleanBody == "" {
		return nil
	}

	return &domain.AttemptForensics{
		TargetURL:       cleanURL,
		RequestHeaders:  reqMap,
		ResponseHeaders: respMap,
		RawErrorBody:    cleanBody,
	}
}

func sanitizeTargetURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return redactSecretsInText(trimmed)
	}
	if u.User != nil {
		u.User = url.User(forensicsRedactedToken)
	}
	q := u.Query()
	mutated := false
	for k := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "key" || lk == "api_key" || lk == "apikey" || lk == "token" || lk == "access_token" || lk == "secret" {
			q.Set(k, forensicsRedactedToken)
			mutated = true
		}
	}
	if mutated {
		u.RawQuery = q.Encode()
	}
	return redactSecretsInText(u.String())
}

func sanitizeRequestHeaders(hdr http.Header) map[string]string {
	if len(hdr) == 0 {
		return nil
	}
	out := make(map[string]string, len(hdr))
	for k, vals := range hdr {
		name := strings.TrimSpace(k)
		if name == "" {
			continue
		}
		if isSensitiveHeader(name) {
			out[name] = forensicsRedactedToken
			continue
		}
		joined := strings.Join(vals, ", ")
		out[name] = redactSecretsInText(joined)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isSensitiveHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "authorization",
		"proxy-authorization",
		"x-api-key",
		"x-goog-api-key",
		"api-key",
		"cookie",
		"set-cookie",
		"x-auth-token",
		"x-access-token",
		"x-secret-key":
		return true
	default:
		return false
	}
}

func extractTracingResponseHeaders(hdr http.Header) map[string]string {
	if len(hdr) == 0 {
		return nil
	}
	out := make(map[string]string)
	for k, vals := range hdr {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" || len(vals) == 0 {
			continue
		}
		if isTracingResponseHeader(lk) {
			out[lk] = redactSecretsInText(strings.Join(vals, ", "))
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isTracingResponseHeader(lowerKey string) bool {
	switch lowerKey {
	case "x-request-id",
		"request-id",
		"cf-ray",
		"retry-after",
		"retry-after-ms",
		"content-type",
		"x-trace-id",
		"openai-processing-ms",
		"openai-organization",
		"anthropic-organization-id":
		return true
	}
	return strings.HasPrefix(lowerKey, "x-ratelimit-") ||
		strings.HasPrefix(lowerKey, "anthropic-ratelimit-")
}

func sanitizeAndCapErrorBody(raw []byte, maxBytes int) string {
	if len(raw) == 0 {
		return ""
	}
	// Redact over a bounded prefix (2x maxBytes) first so a secret sitting right
	// across the 16 KB boundary cannot leak a partial prefix before truncation.
	scanLimit := maxBytes * 2
	truncatedBeforeScan := false
	chunk := raw
	if len(chunk) > scanLimit {
		chunk = chunk[:scanLimit]
		truncatedBeforeScan = true
	}

	cleaned := redactSecretsInText(string(chunk))
	if len(cleaned) <= maxBytes && !truncatedBeforeScan {
		return cleaned
	}

	const suffix = "\n...[truncated]"
	cut := maxBytes - len(suffix)
	if cut < 0 {
		cut = maxBytes
	}
	if cut > len(cleaned) {
		cut = len(cleaned)
	}
	for cut > 0 && !utf8.RuneStart(cleaned[cut]) {
		cut--
	}
	if maxBytes >= len(suffix) {
		return cleaned[:cut] + suffix
	}
	return cleaned[:cut]
}

func redactSecretsInText(s string) string {
	if s == "" {
		return ""
	}
	s = forensicsSKPattern.ReplaceAllString(s, "sk-"+forensicsRedactedToken)
	s = forensicsAIzaPattern.ReplaceAllString(s, "AIza"+forensicsRedactedToken)
	s = forensicsBearerPattern.ReplaceAllString(s, "Bearer "+forensicsRedactedToken)
	return s
}
