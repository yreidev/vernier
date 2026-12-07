package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tmaxmax/go-sse"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/health"
	"github.com/yreidev/vernier/internal/protocol"
)

// SyncModels fetches the upstream's model catalog (/v1/models or /v1beta/models),
// parsing OpenAI, Anthropic, and Gemini response schemas into a deduplicated sorted list.
func (e *Engine) SyncModels(ctx context.Context, upstream *domain.Upstream, secret string) ([]string, error) {
	if upstream == nil {
		return nil, errors.New("upstream is nil")
	}
	modelsURL := protocol.BuildModelsURL(upstream)
	if modelsURL == "" {
		return nil, errors.New("upstream base_url is empty")
	}

	headers := protocol.BuildUpstreamHeaders(upstream, secret, nil)
	client := e.pool.Get(upstream.ID, upstream.ProxyURL)
	r := client.R().SetContext(ctx)
	for k, vals := range headers {
		for _, v := range vals {
			r.SetHeader(k, v)
		}
	}

	resp, err := r.Get(modelsURL)
	if err != nil {
		if resp != nil && resp.Response != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("sync models request failed: %w", err)
	}
	if resp.Response == nil || resp.Body == nil {
		return nil, errors.New("empty response from upstream models endpoint")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read models response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream models endpoint returned HTTP %d: %s", resp.StatusCode, extractErrorMessage(body))
	}
	if !gjson.ValidBytes(body) {
		return nil, errors.New("upstream models endpoint returned invalid JSON")
	}

	root := gjson.ParseBytes(body)
	set := make(map[string]struct{})
	addModel := func(id string) {
		id = strings.TrimSpace(id)
		id = strings.TrimPrefix(id, "models/")
		if id != "" {
			set[id] = struct{}{}
		}
	}

	// OpenAI / Anthropic format: {"data": [{"id": "..."}]}
	if data := root.Get("data"); data.IsArray() {
		data.ForEach(func(_, item gjson.Result) bool {
			if id := item.Get("id").String(); id != "" {
				addModel(id)
			} else if item.Type == gjson.String {
				addModel(item.String())
			}
			return true
		})
	}
	// Gemini format: {"models": [{"name": "models/gemini-2.5-pro"}]}
	if models := root.Get("models"); models.IsArray() {
		models.ForEach(func(_, item gjson.Result) bool {
			if name := item.Get("name").String(); name != "" {
				addModel(name)
			} else if id := item.Get("id").String(); id != "" {
				addModel(id)
			} else if item.Type == gjson.String {
				addModel(item.String())
			}
			return true
		})
	}
	// Bare array fallback: [{"id": "..."}] or ["..."]
	if len(set) == 0 && root.IsArray() {
		root.ForEach(func(_, item gjson.Result) bool {
			if item.Type == gjson.String {
				addModel(item.String())
			} else if id := item.Get("id").String(); id != "" {
				addModel(id)
			} else if name := item.Get("name").String(); name != "" {
				addModel(name)
			}
			return true
		})
	}

	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

const defaultProbeRequestTimeout = 20 * time.Second

// ProbeResult captures the result of an active single-key health probe.
type ProbeResult struct {
	KeyID          string `json:"keyId"`
	OK             bool   `json:"ok"`
	StatusCode     int    `json:"statusCode"`
	LatencyMs      int64  `json:"latencyMs"`
	Model          string `json:"model"`
	Error          string `json:"error,omitempty"`
	HealthRecorded bool   `json:"-"`
}

// ProbeKey performs a lightweight real request against a single (upstream, key, model)
// and updates HealthProvider via RecordProbeResult.
func (e *Engine) ProbeKey(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) ProbeResult {
	return e.probeKey(ctx, upstream, key, model, true)
}

func (e *Engine) probeKey(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string, recordHealth bool) ProbeResult {
	start := time.Now()
	res := ProbeResult{Model: strings.TrimSpace(model)}
	if key != nil {
		res.KeyID = key.ID
	}
	if upstream == nil || key == nil {
		res.Error = "upstream or key is nil"
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultProbeRequestTimeout)
		defer cancel()
	}

	if res.Model == "" {
		res.Model = defaultProbeModel(upstream, key)
	}
	if recordHealth && e.health != nil {
		res.HealthRecorded = true
	}

	stream := upstream.Protocol == domain.ProtocolOpenAIResponses
	payload := buildProbePayload(upstream.Protocol, res.Model)
	targetURL := protocol.BuildUpstreamURL(upstream, res.Model, probeOperation(upstream.Protocol), stream)
	headers := protocol.BuildUpstreamHeaders(upstream, key.SecretPlain, nil)

	client := e.pool.Get(upstream.ID, upstream.ProxyURL)
	r := client.R().SetContext(ctx).SetBodyBytes(payload)
	for k, vals := range headers {
		for _, v := range vals {
			r.SetHeader(k, v)
		}
	}

	resp, err := r.Post(targetURL)
	if err != nil {
		res.LatencyMs = time.Since(start).Milliseconds()
		if resp != nil && resp.Response != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		res.OK = false
		res.Error = err.Error()
		if recordHealth && e.health != nil {
			e.health.RecordProbeResult(key.ID, res.Model, false, float64(res.LatencyMs), time.Now())
		}
		return res
	}
	if resp.Response == nil {
		res.LatencyMs = time.Since(start).Milliseconds()
		res.OK = false
		res.Error = "nil HTTP response"
		if recordHealth && e.health != nil {
			e.health.RecordProbeResult(key.ID, res.Model, false, float64(res.LatencyMs), time.Now())
		}
		return res
	}

	res.StatusCode = resp.StatusCode
	var body []byte
	if resp.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyReadBytes))
		_ = resp.Body.Close()
	}
	res.LatencyMs = time.Since(start).Milliseconds()

	var sseErrMsg string
	if resp.StatusCode == http.StatusOK {
		if gjson.ValidBytes(body) {
			root := gjson.ParseBytes(body)
			errField := root.Get("error")
			hasEmbeddedErr := (errField.Exists() && errField.Type != gjson.Null) ||
				root.Get("type").String() == "error" ||
				root.Get("status").String() == "failed"
			if !hasEmbeddedErr {
				res.OK = true
				if recordHealth && e.health != nil {
					e.health.RecordProbeResult(key.ID, res.Model, true, float64(res.LatencyMs), time.Now())
				}
				return res
			}
		} else if isSSEProbeResponse(resp.Header, body) {
			ok, errMsg := evaluateProbeSSE(body)
			if ok {
				res.OK = true
				if recordHealth && e.health != nil {
					e.health.RecordProbeResult(key.ID, res.Model, true, float64(res.LatencyMs), time.Now())
				}
				return res
			}
			sseErrMsg = errMsg
		}
	}

	res.OK = false
	if sseErrMsg != "" {
		res.Error = sseErrMsg
	} else {
		res.Error = extractErrorMessage(body)
	}
	if res.Error == "" {
		res.Error = fmt.Sprintf("上游拨测返回 HTTP %d", resp.StatusCode)
	}
	if recordHealth && e.health != nil {
		// Do not penalize whole-key health with a 2m cooldown when the probe failed due to
		// client payload parameter rejection (400/422) or single-model 404.
		if resp.StatusCode != http.StatusOK {
			ce := ClassifyHTTPResponse(resp.StatusCode, resp.Header, body)
			if ce.Class != domain.ErrClassClientInvalid && ce.Class != domain.ErrClassModelUnavailable && ce.Class != domain.ErrClassContextExceeded {
				e.health.RecordProbeResult(key.ID, res.Model, false, float64(res.LatencyMs), time.Now())
			}
		} else {
			e.health.RecordProbeResult(key.ID, res.Model, false, float64(res.LatencyMs), time.Now())
		}
	}
	return res
}

func isSSEProbeResponse(headers http.Header, body []byte) bool {
	if headers != nil {
		ct := strings.ToLower(headers.Get("Content-Type"))
		if strings.Contains(ct, "text/event-stream") {
			return true
		}
	}
	trimmed := bytes.TrimSpace(body)
	return bytes.HasPrefix(trimmed, []byte("event:")) ||
		bytes.HasPrefix(trimmed, []byte("data:")) ||
		bytes.HasPrefix(trimmed, []byte(":"))
}

func evaluateProbeSSE(body []byte) (bool, string) {
	sawValidEvent := false
	for ev, err := range sse.Read(bytes.NewReader(body), nil) {
		if err != nil {
			return false, fmt.Sprintf("SSE 拨测流解析失败: %v", err)
		}
		if msg, isErr := detectEmbeddedStreamError(ev); isErr {
			return false, msg
		}
		if isKeepaliveSSEEvent(ev) {
			continue
		}
		data := strings.TrimSpace(ev.Data)
		if data == "" || data == "[DONE]" {
			continue
		}
		if gjson.Valid(data) {
			root := gjson.Parse(data)
			if root.Get("status").String() == "failed" || root.Get("response.status").String() == "failed" {
				if m := extractErrorMessage([]byte(data)); m != "" && m != "上游返回异常 JSON 响应" {
					return false, m
				}
				return false, "响应状态 failed"
			}
			if respErr := root.Get("response.error"); respErr.Exists() && respErr.Type != gjson.Null {
				if m := extractErrorMessage([]byte(data)); m != "" && m != "上游返回异常 JSON 响应" {
					return false, m
				}
				return false, "上游流响应包含错误"
			}
			sawValidEvent = true
		}
	}
	if !sawValidEvent {
		return false, "上游返回空 SSE 流"
	}
	return true, ""
}

// HealthProbeFunc returns a health.ProbeFunc adapter bound to Engine's HTTP probe
// without mutating health state directly (Prober.RunOnce records recovery on success).
func (e *Engine) HealthProbeFunc() health.ProbeFunc {
	return func(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) (bool, float64, error) {
		r := e.probeKey(ctx, upstream, key, model, false)
		if !r.OK && r.Error != "" {
			return false, float64(r.LatencyMs), errors.New(r.Error)
		}
		return r.OK, float64(r.LatencyMs), nil
	}
}

func defaultProbeModel(up *domain.Upstream, key *domain.UpstreamKey) string {
	if up.ProbeModel != "" {
		return up.ProbeModel
	}
	if key != nil && len(key.ModelAllowlist) > 0 {
		if m := pickPreferredProbeModel(key.ModelAllowlist); m != "" {
			return m
		}
	}
	if m := pickPreferredProbeModel(up.SupportedModels); m != "" {
		return m
	}
	switch up.Protocol {
	case domain.ProtocolAnthropic:
		return "claude-3-5-haiku-latest"
	case domain.ProtocolGemini:
		return "gemini-2.5-flash"
	default:
		return "gpt-4o-mini"
	}
}

func pickPreferredProbeModel(models []string) string {
	isNonTextModel := func(lower string) bool {
		for _, skip := range []string{
			"embedding", "rerank", "moderation", "whisper", "tts",
			"dall-e", "imagen", "flux", "audio", "realtime", "transcribe",
		} {
			if strings.Contains(lower, skip) {
				return true
			}
		}
		return false
	}

	// Prefer lightweight fast generation models over arbitrary first entry like "auto".
	for _, kw := range []string{
		"gpt-4o-mini", "gpt-4.1-mini", "gpt-5-mini",
		"haiku", "flash", "mini",
		"gpt-4o", "gpt-4.1", "gpt-5", "sonnet", "gemini", "deepseek-chat",
	} {
		for _, raw := range models {
			m := strings.TrimSpace(raw)
			if m == "" || strings.Contains(m, "*") {
				continue
			}
			lower := strings.ToLower(m)
			if isNonTextModel(lower) {
				continue
			}
			if strings.Contains(lower, kw) {
				return m
			}
		}
	}

	var fallbackAuto string
	for _, raw := range models {
		m := strings.TrimSpace(raw)
		if m == "" || strings.Contains(m, "*") {
			continue
		}
		lower := strings.ToLower(m)
		if isNonTextModel(lower) {
			continue
		}
		if lower == "auto" {
			fallbackAuto = m
			continue
		}
		return m
	}
	return fallbackAuto
}

func probeOperation(proto domain.Protocol) string {
	switch proto {
	case domain.ProtocolAnthropic:
		return "messages"
	case domain.ProtocolOpenAIResponses:
		return "responses"
	case domain.ProtocolGemini:
		return "generate"
	default:
		return "chat"
	}
}

func buildProbePayload(proto domain.Protocol, model string) []byte {
	switch proto {
	case domain.ProtocolAnthropic:
		b, _ := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 8,
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
		})
		return b
	case domain.ProtocolOpenAIResponses:
		// OpenAI /v1/responses enforces max_output_tokens >= 16 on official endpoints;
		// Codex Responses upstreams require input as a message array and stream=true.
		b, _ := json.Marshal(map[string]any{
			"model":             model,
			"max_output_tokens": 16,
			"stream":            true,
			"input": []map[string]any{
				{
					"role": "user",
					"content": []map[string]any{
						{"type": "input_text", "text": "hi"},
					},
				},
			},
		})
		return b
	case domain.ProtocolGemini:
		b, _ := json.Marshal(map[string]any{
			"contents":         []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "hi"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 8},
		})
		return b
	default:
		b, _ := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 8,
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
		})
		return b
	}
}
