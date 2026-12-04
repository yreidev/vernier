package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxTitleRunes      = 100
	MaxShortRunes      = 200
	MaxTagRunes        = 32
	MaxTagsCount       = 10
	MaxDespBytes       = 32768
	defaultSendTimeout = 15 * time.Second
	defaultRetryAfter  = 10 * time.Second
	truncatedNote      = "\n…（内容过长，已截断）"
	maxRespReadBytes   = 64 * 1024
)

var (
	// Strictly enforces scx-<numeric uid>-<base62 key> per SCMax specification.
	sendKeyRe    = regexp.MustCompile(`^scx-(\d+)-([A-Za-z0-9]{16,64})$`)
	spaceRe      = regexp.MustCompile(`[\p{Cc}\s]+`)
	stripMdRe    = regexp.MustCompile("[*_`~#>]+")
	mdLinkTextRe = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
)

// SendError represents a failure sending a ServerChan Max notification, preserving
// permanence vs retry/cooldown guidance per SCMax firewall and business error codes.
type SendError struct {
	StatusCode int
	Code       string
	RequestID  string
	RetryAfter time.Duration
	Permanent  bool
	Err        error
}

func (e *SendError) Error() string {
	if e == nil || e.Err == nil {
		return "serverchan_max error"
	}
	return e.Err.Error()
}

func (e *SendError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// LinkItem defines a trailing HTTPS reference link rendered in message footer.
type LinkItem struct {
	Label string
	URL   string
}

// ActionButton defines an ActionMotion button appended as a standalone Markdown paragraph.
type ActionButton struct {
	Label string
	Href  string
}

// Message describes a ServerChan Max push notification payload.
type Message struct {
	Title         string
	Short         string
	Body          string
	Tags          []string
	Links         []LinkItem
	ActionButtons []ActionButton
}

// SendResult captures server confirmation metadata returned by POST /v1/send.
type SendResult struct {
	PushID    string
	MessageID string
	RequestID string
}

// Client sends notifications to a ServerChan Max exclusive push endpoint.
type Client struct {
	sendKey     string
	baseURL     string
	httpClient  *http.Client
	retryDelays []time.Duration
}

// ParseSendKey validates a ServerChan Max SendKey (`scx-<uid>-<key>`) and returns
// its numeric UID and canonical exclusive base URL (`https://<uid>.max.ft07.com`).
func ParseSendKey(raw string) (uid string, defaultBase string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("serverchan_max: SendKey 不能为空")
	}
	m := sendKeyRe.FindStringSubmatch(trimmed)
	if len(m) != 3 {
		return "", "", errors.New("serverchan_max: SendKey 必须符合 scx-<数字UID>-<16~64位字符>（前缀 scx- 区分大小写）")
	}
	if strings.TrimLeft(m[1], "0") == "" {
		return "", "", errors.New("serverchan_max: SendKey 中的 UID 必须为正整数")
	}
	return m[1], "https://" + m[1] + ".max.ft07.com", nil
}

// NormalizeTags cleans, deduplicates, truncates (<=32 runes), and caps tags at 10 items.
func NormalizeTags(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		tag := normalizeSingleTag(item)
		if tag == "" {
			continue
		}
		if _, exists := seen[tag]; exists {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	if len(out) > MaxTagsCount {
		return nil, fmt.Errorf("serverchan_max: 最多配置 %d 个标签", MaxTagsCount)
	}
	return out, nil
}

func normalizeSingleTag(s string) string {
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	if s == "" {
		return ""
	}
	if runes := []rune(s); len(runes) > MaxTagRunes {
		return string(runes[:MaxTagRunes])
	}
	return s
}

// NewClient constructs a ServerChan Max HTTP client from a SendKey and optional custom base URL.
func NewClient(sendKey string, customEndpoint string, httpClient *http.Client) (*Client, error) {
	_, defaultBase, err := ParseSendKey(sendKey)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(strings.TrimSpace(customEndpoint), "/")
	if base == "" {
		base = defaultBase
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultSendTimeout}
	}
	return &Client{
		sendKey:     strings.TrimSpace(sendKey),
		baseURL:     base,
		httpClient:  httpClient,
		retryDelays: []time.Duration{2 * time.Second, 5 * time.Second},
	}, nil
}

type sendPayload struct {
	Title string   `json:"title"`
	Short string   `json:"short,omitempty"`
	Desp  string   `json:"desp,omitempty"`
	Tags  []string `json:"tags,omitempty"`
}

type rawSendResponse struct {
	PushID     json.RawMessage `json:"pushid"`
	MessageID  json.RawMessage `json:"message_id"`
	Code       string          `json:"code"`
	Error      string          `json:"error"`
	Scope      string          `json:"scope"`
	Message    string          `json:"message"`
	RetryAfter json.RawMessage `json:"retry_after"`
	Data       *struct {
		PushID    json.RawMessage `json:"pushid"`
		MessageID json.RawMessage `json:"message_id"`
	} `json:"data,omitempty"`
}

// Send transmits msg to POST <base>/v1/send, obeying SCMax's strict retry and 429 rules:
// never retries 400/401/403/413/429 or permanent codes; retries 5xx / network errors up to 2 times.
func (c *Client) Send(ctx context.Context, msg Message) (*SendResult, error) {
	if c == nil {
		return nil, errors.New("serverchan_max: client is nil")
	}
	tags, _ := NormalizeTags(dedupTags(msg.Tags))
	payload := sendPayload{
		Title: normalizeTitle(msg.Title),
		Short: normalizeShort(msg),
		Desp:  buildDesp(msg),
		Tags:  tags,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("serverchan_max: encode payload: %w", err)
	}

	maxAttempts := 1 + len(c.retryDelays)
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := c.retryDelays[attempt-1]
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, c.redactErr(ctx.Err())
			case <-timer.C:
			}
		}

		res, retryable, err := c.sendOnce(ctx, encoded)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !retryable {
			return nil, err
		}
	}
	return nil, lastErr
}

func (c *Client) sendOnce(ctx context.Context, encoded []byte) (*SendResult, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/send", bytes.NewReader(encoded))
	if err != nil {
		return nil, false, c.redactErr(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.sendKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Vernier/0.1")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, true, c.redactErr(fmt.Errorf("serverchan_max: request failed: %w", err))
	}
	defer resp.Body.Close()

	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRespReadBytes))
	if readErr != nil {
		return nil, true, c.redactErr(fmt.Errorf("serverchan_max: read response: %w", readErr))
	}
	rawBody = bytes.TrimSpace(rawBody)
	reqID := strings.TrimSpace(resp.Header.Get("X-Request-ID"))

	var parsed rawSendResponse
	jsonOK := len(rawBody) > 0 && json.Unmarshal(rawBody, &parsed) == nil

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if jsonOK {
			pushID, msgID := extractIDs(parsed)
			if pushID != "" || msgID != "" {
				if pushID == "" {
					pushID = msgID
				}
				if msgID == "" {
					msgID = pushID
				}
				return &SendResult{
					PushID:    pushID,
					MessageID: msgID,
					RequestID: reqID,
				}, false, nil
			}
		}
		errMsg := formatSCMaxError(resp.StatusCode, "missing pushid", rawBody, parsed, reqID, "")
		return nil, !isPermanentCode(parsed.Code), &SendError{
			StatusCode: resp.StatusCode,
			Code:       strings.TrimSpace(parsed.Code),
			RequestID:  reqID,
			Permanent:  isPermanentCode(parsed.Code),
			Err:        c.redactErr(errMsg),
		}
	}

	retryHeader := strings.TrimSpace(resp.Header.Get("Retry-After"))
	errMsg := formatSCMaxError(resp.StatusCode, resp.Status, rawBody, parsed, reqID, retryHeader)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		// 429 must NEVER be blindly retried inside Send; surface RetryAfter to caller/cooldown.
		return nil, false, &SendError{
			StatusCode: resp.StatusCode,
			Code:       strings.TrimSpace(parsed.Code),
			RequestID:  reqID,
			RetryAfter: parseRetryAfter(parsed.RetryAfter, retryHeader),
			Err:        c.redactErr(errMsg),
		}
	case resp.StatusCode >= 500:
		return nil, true, &SendError{
			StatusCode: resp.StatusCode,
			Code:       strings.TrimSpace(parsed.Code),
			RequestID:  reqID,
			Err:        c.redactErr(errMsg),
		}
	case resp.StatusCode == http.StatusBadRequest,
		resp.StatusCode == http.StatusUnauthorized,
		resp.StatusCode == http.StatusForbidden,
		resp.StatusCode == http.StatusNotFound,
		resp.StatusCode == http.StatusRequestEntityTooLarge,
		isPermanentCode(parsed.Code):
		return nil, false, &SendError{
			StatusCode: resp.StatusCode,
			Code:       strings.TrimSpace(parsed.Code),
			RequestID:  reqID,
			Permanent:  true,
			Err:        c.redactErr(errMsg),
		}
	default:
		return nil, false, &SendError{
			StatusCode: resp.StatusCode,
			Code:       strings.TrimSpace(parsed.Code),
			RequestID:  reqID,
			Err:        c.redactErr(errMsg),
		}
	}
}

func (c *Client) redactErr(err error) error {
	if err == nil {
		return nil
	}
	if c == nil || c.sendKey == "" {
		return err
	}
	msg := strings.ReplaceAll(err.Error(), c.sendKey, "[REDACTED]")
	msg = strings.ReplaceAll(msg, url.QueryEscape(c.sendKey), "[REDACTED]")
	return errors.New(msg)
}

func normalizeTitle(raw string) string {
	t := strings.TrimSpace(spaceRe.ReplaceAllString(raw, " "))
	if t == "" {
		return "Vernier 通知"
	}
	return truncateRunes(t, MaxTitleRunes)
}

func normalizeShort(msg Message) string {
	raw := strings.TrimSpace(spaceRe.ReplaceAllString(msg.Short, " "))
	if raw == "" {
		for _, line := range strings.Split(strings.ReplaceAll(msg.Body, "\r\n", "\n"), "\n") {
			cleaned := mdLinkTextRe.ReplaceAllString(line, "$1")
			cleaned = stripMdRe.ReplaceAllString(cleaned, " ")
			cleaned = strings.TrimSpace(spaceRe.ReplaceAllString(cleaned, " "))
			if cleaned != "" {
				raw = cleaned
				break
			}
		}
	}
	if raw == "" {
		return ""
	}
	return truncateRunes(raw, MaxShortRunes)
}

func buildDesp(msg Message) string {
	body := strings.TrimSpace(msg.Body)
	footer := buildFooter(msg)
	if body == "" && footer == "" {
		return ""
	}
	if footer == "" {
		return truncateUTF8Bytes(body, MaxDespBytes)
	}
	if body == "" {
		return truncateUTF8Bytes(strings.TrimSpace(footer), MaxDespBytes)
	}
	if len(body)+len(footer) <= MaxDespBytes {
		return body + footer
	}
	if len(footer) >= MaxDespBytes/2 {
		return truncateUTF8Bytes(body+footer, MaxDespBytes)
	}
	return truncateUTF8Bytes(body, MaxDespBytes-len(footer)) + footer
}

func buildFooter(msg Message) string {
	var b strings.Builder
	if len(msg.Links) > 0 {
		parts := make([]string, 0, len(msg.Links))
		for _, link := range msg.Links {
			label := strings.TrimSpace(strings.ReplaceAll(link.Label, "]", `\]`))
			if label == "" {
				continue
			}
			if _, ok := IsPublicHTTPSURL(link.URL); !ok {
				continue
			}
			parts = append(parts, fmt.Sprintf("[%s](%s)", label, strings.TrimSpace(link.URL)))
		}
		if len(parts) > 0 {
			b.WriteString("\n\n")
			b.WriteString(strings.Join(parts, " · "))
		}
	}
	for _, btn := range msg.ActionButtons {
		if strings.TrimSpace(btn.Label) == "" || strings.TrimSpace(btn.Href) == "" {
			continue
		}
		// SCMax ActionMotion rule: each sc.button=1 link must occupy its own standalone paragraph.
		label := strings.NewReplacer("[", "", "]", "", "\r", " ", "\n", " ").Replace(strings.TrimSpace(btn.Label))
		b.WriteString("\n\n[")
		b.WriteString(label)
		b.WriteString("](")
		b.WriteString(strings.TrimSpace(btn.Href))
		b.WriteString(")")
	}
	return b.String()
}

func dedupTags(in []string) []string {
	if len(in) <= MaxTagsCount {
		return in
	}
	return in[:MaxTagsCount]
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(truncatedNote) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(truncatedNote)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncatedNote
}

func extractIDs(r rawSendResponse) (pushID, msgID string) {
	pushID = jsonScalarString(r.PushID)
	msgID = jsonScalarString(r.MessageID)
	if r.Data != nil {
		if pushID == "" {
			pushID = jsonScalarString(r.Data.PushID)
		}
		if msgID == "" {
			msgID = jsonScalarString(r.Data.MessageID)
		}
	}
	return pushID, msgID
}

func jsonScalarString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&num); err == nil {
		return strings.TrimSpace(num.String())
	}
	return ""
}

func parseRetryAfter(rawJSON json.RawMessage, headerVal string) time.Duration {
	if d := parsePositiveSeconds(jsonScalarString(rawJSON)); d > 0 {
		return d
	}
	if d := parsePositiveSeconds(headerVal); d > 0 {
		return d
	}
	return defaultRetryAfter
}

func parsePositiveSeconds(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
		return time.Duration(math.Ceil(f)) * time.Second
	}
	return 0
}

func isPermanentCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "invalid_key",
		"key_disabled",
		"banned",
		"ip_blocked",
		"host_mismatch",
		"invalid_title",
		"invalid_body",
		"too_large":
		return true
	default:
		return false
	}
}

func formatSCMaxError(status int, fallback string, rawBody []byte, r rawSendResponse, reqID string, retryHeader string) error {
	var detail string
	if status == http.StatusTooManyRequests && len(rawBody) == 0 {
		detail = "firewall_silent"
	} else {
		code := strings.TrimSpace(r.Code)
		errField := strings.TrimSpace(r.Error)
		scope := strings.TrimSpace(r.Scope)
		msg := strings.TrimSpace(r.Message)
		if errField == "too_many_requests" && scope != "" {
			errField = errField + "(" + scope + ")"
		}
		switch {
		case code != "" && msg != "":
			detail = code + ": " + msg
		case errField != "" && msg != "":
			detail = errField + ": " + msg
		case msg != "":
			detail = msg
		case code != "":
			detail = code
		case errField != "":
			detail = errField
		default:
			detail = strings.TrimSpace(fallback)
			if detail == "" {
				detail = fmt.Sprintf("HTTP %d", status)
			}
		}
	}
	var extras []string
	if status == http.StatusTooManyRequests {
		if d := parseRetryAfter(r.RetryAfter, retryHeader); d > 0 && (len(r.RetryAfter) > 0 || retryHeader != "") {
			extras = append(extras, fmt.Sprintf("retry_after=%ds", int(d/time.Second)))
		}
	}
	if reqID != "" {
		extras = append(extras, "request_id="+reqID)
	}
	if len(extras) > 0 {
		detail += " (" + strings.Join(extras, ", ") + ")"
	}
	return fmt.Errorf("serverchan_max %d: %s", status, detail)
}
