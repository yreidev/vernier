package executor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/yreidev/vernier/internal/domain"
)

// ClassifiedError captures the semantic classification of an upstream failure.
type ClassifiedError struct {
	Class           domain.ErrorClass
	StatusCode      int
	RetryAfter      time.Duration
	Retryable       bool
	PassthroughStop bool
	MatchedRule     string
	Message         string
	Body            []byte
	ContentType     string
	GateVerdict     string
	Cause           error
}

func (e *ClassifiedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("%s (status=%d): %s", e.Class, e.StatusCode, e.Message)
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s (status=%d): %v", e.Class, e.StatusCode, e.Cause)
	}
	return fmt.Sprintf("%s (status=%d)", e.Class, e.StatusCode)
}

func (e *ClassifiedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ParseRetryAfter parses standard Retry-After (delta-seconds or HTTP-date),
// Retry-After-Ms, and rate-limit reset headers into a non-negative duration.
func ParseRetryAfter(h http.Header) time.Duration {
	if h == nil {
		return 0
	}

	if v := strings.TrimSpace(h.Get("Retry-After-Ms")); v != "" {
		if ms, err := strconv.ParseFloat(v, 64); err == nil && ms > 0 && !math.IsNaN(ms) && !math.IsInf(ms, 0) {
			return time.Duration(ms * float64(time.Millisecond))
		}
	}

	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if d := parseRetryAfterValue(v, time.Now()); d > 0 {
			return d
		}
	}

	if v := strings.TrimSpace(h.Get("X-Retry-After")); v != "" {
		if d := parseRetryAfterValue(v, time.Now()); d > 0 {
			return d
		}
	}

	for _, hdr := range []string{"X-Ratelimit-Reset-Requests", "X-Ratelimit-Reset-Tokens"} {
		if v := strings.TrimSpace(h.Get(hdr)); v != "" {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				return d
			}
		}
	}
	return 0
}

func parseRetryAfterValue(val string, now time.Time) time.Duration {
	if secs, err := strconv.ParseFloat(val, 64); err == nil {
		if secs > 0 && !math.IsNaN(secs) && !math.IsInf(secs, 0) {
			return time.Duration(secs * float64(time.Second))
		}
		return 0
	}
	if t, err := http.ParseTime(val); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
		return 0
	}
	if d, err := time.ParseDuration(val); err == nil && d > 0 {
		return d
	}
	return 0
}

// ClassifyHTTPResponse applies the 7-level semantic error classifier to a non-200 HTTP response.
func ClassifyHTTPResponse(statusCode int, headers http.Header, body []byte) *ClassifiedError {
	msg := extractErrorMessage(body)
	lower := strings.ToLower(msg + " " + string(body))
	retryAfter := ParseRetryAfter(headers)
	contentType := ""
	if headers != nil {
		contentType = headers.Get("Content-Type")
	}

	ce := &ClassifiedError{
		StatusCode:  statusCode,
		RetryAfter:  retryAfter,
		Message:     msg,
		Body:        body,
		ContentType: contentType,
	}

	// 1. Payment / exhausted balance (402 or explicit billing/quota depletion phrases).
	if statusCode == http.StatusPaymentRequired || hasPaymentPhrase(lower) {
		ce.Class = domain.ErrClassPayment
		ce.Retryable = true
		return ce
	}

	// 2. Model unavailable / unauthorized for specific model (key×model isolation).
	if hasModelUnavailablePhrase(lower) || (statusCode == http.StatusNotFound && strings.Contains(lower, "model")) {
		ce.Class = domain.ErrClassModelUnavailable
		ce.Retryable = true
		return ce
	}

	// 3. Auth error (401/403).
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		ce.Class = domain.ErrClassAuth
		ce.Retryable = true
		return ce
	}

	// 4. Rate limit / overloaded (429, 529, or explicit rate-limit/overloaded phrases).
	if statusCode == http.StatusTooManyRequests || statusCode == 529 || hasRateLimitPhrase(lower) {
		ce.Class = domain.ErrClassRateLimit
		ce.Retryable = true
		return ce
	}

	// 5. Model 404 without "model" keyword in minimal provider error bodies.
	if statusCode == http.StatusNotFound {
		ce.Class = domain.ErrClassModelUnavailable
		ce.Retryable = true
		return ce
	}

	// 6. Context length / prompt token window exceeded (triggers context fallback model jump-in).
	if hasContextExceededPhrase(lower) {
		ce.Class = domain.ErrClassContextExceeded
		ce.Retryable = false
		return ce
	}

	// 7. Client-side invalid payload / policy block (400/413/422 etc.): non-retryable, no health penalty.
	if statusCode >= 400 && statusCode < 500 && statusCode != http.StatusRequestTimeout {
		ce.Class = domain.ErrClassClientInvalid
		ce.Retryable = false
		return ce
	}

	// 8. Server / timeout / gateway error (408, 5xx).
	ce.Class = domain.ErrClassServerOrTransport
	ce.Retryable = true
	return ce
}

// ClassifyTransportError classifies network/TLS/DNS/timeout transport failures.
func ClassifyTransportError(err error) *ClassifiedError {
	if err == nil {
		return nil
	}
	statusCode := 0
	if errors.Is(err, context.DeadlineExceeded) {
		statusCode = http.StatusGatewayTimeout
	}
	return &ClassifiedError{
		Class:      domain.ErrClassServerOrTransport,
		StatusCode: statusCode,
		Retryable:  true,
		Message:    err.Error(),
		Cause:      err,
	}
}

func extractErrorMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	if gjson.ValidBytes(body) {
		root := gjson.ParseBytes(body)
		for _, path := range []string{
			"error.message",
			"error.detail",
			"error.code",
			"error.type",
			"message",
			"msg",
			"detail",
			"error_description",
			"0.error.message",
		} {
			if r := root.Get(path); r.Exists() && r.Type != gjson.Null && strings.TrimSpace(r.String()) != "" {
				return truncateRunes(strings.TrimSpace(r.String()), 160)
			}
		}
		if e := root.Get("error"); e.Exists() && e.Type == gjson.String && strings.TrimSpace(e.String()) != "" {
			return truncateRunes(strings.TrimSpace(e.String()), 160)
		}
		if st := strings.TrimSpace(root.Get("status").String()); st != "" {
			if reason := strings.TrimSpace(root.Get("incomplete_details.reason").String()); reason != "" {
				return fmt.Sprintf("响应状态 %s (%s)", st, reason)
			}
			return fmt.Sprintf("响应状态 %s", st)
		}
		return "上游返回异常 JSON 响应"
	}

	lowerTrimmed := strings.ToLower(trimmed)
	if strings.HasPrefix(lowerTrimmed, "<!doctype html") || strings.HasPrefix(lowerTrimmed, "<html") {
		if start := strings.Index(lowerTrimmed, "<title>"); start >= 0 {
			rest := trimmed[start+len("<title>"):]
			if end := strings.Index(strings.ToLower(rest), "</title>"); end > 0 {
				title := strings.TrimSpace(rest[:end])
				if title != "" {
					return truncateRunes(title, 120)
				}
			}
		}
		return "上游网关返回 HTML 错误页面"
	}

	// Collapse whitespace/newlines for plain-text error bodies.
	compact := strings.Join(strings.Fields(trimmed), " ")
	return truncateRunes(compact, 160)
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func hasPaymentPhrase(lower string) bool {
	phrases := []string{
		"insufficient_quota",
		"insufficient balance",
		"credit balance is too low",
		"billing_not_active",
		"billing_hard_limit",
		"exceeded your current quota",
		"payment required",
		"out of credits",
		"account has been depleted",
		"no remaining credits",
		"quota exhausted",
	}
	for _, p := range phrases {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func hasModelUnavailablePhrase(lower string) bool {
	phrases := []string{
		"model_not_found",
		"model not found",
		"does not have access to model",
		"not allowed to use model",
		"model is not available",
		"unsupported model",
		"unknown model",
		"invalid model",
		"not found for api version",
		"not supported for generatecontent",
		"no such model",
		"model does not exist",
	}
	for _, p := range phrases {
		if strings.Contains(lower, p) {
			return true
		}
	}
	if strings.Contains(lower, "model") && strings.Contains(lower, "does not exist") {
		return true
	}
	return false
}

func hasRateLimitPhrase(lower string) bool {
	phrases := []string{
		"rate_limit",
		"rate limit",
		"too many requests",
		"overloaded_error",
		"overloaded",
		"resource_exhausted",
		"requests per min",
		"tokens per min",
		"throttl",
	}
	for _, p := range phrases {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func hasContextExceededPhrase(lower string) bool {
	phrases := []string{
		"context_length_exceeded",
		"maximum context length",
		"prompt is too long",
		"input is too long",
		"exceeds the context window",
		"token limit",
		"exceeds the maximum number of tokens",
	}
	for _, p := range phrases {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}
