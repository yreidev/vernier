package executor

import (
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

// ProbeResult captures the result of an active single-key health probe.
type ProbeResult struct {
	KeyID      string `json:"keyId"`
	OK         bool   `json:"ok"`
	StatusCode int    `json:"statusCode"`
	LatencyMs  int64  `json:"latencyMs"`
	Model      string `json:"model"`
	Error      string `json:"error,omitempty"`
}

// ProbeKey performs a lightweight real request against a single (upstream, key, model)
// and updates HealthProvider via RecordProbeResult.
func (e *Engine) ProbeKey(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) ProbeResult {
	start := time.Now()
	res := ProbeResult{Model: strings.TrimSpace(model)}
	if key != nil {
		res.KeyID = key.ID
	}
	if upstream == nil || key == nil {
		res.Error = "upstream or key is nil"
		return res
	}

	if res.Model == "" {
		res.Model = defaultProbeModel(upstream)
	}

	payload := buildProbePayload(upstream.Protocol, res.Model)
	targetURL := protocol.BuildUpstreamURL(upstream, res.Model, probeOperation(upstream.Protocol), false)
	headers := protocol.BuildUpstreamHeaders(upstream, key.SecretPlain, nil)

	client := e.pool.Get(upstream.ID, upstream.ProxyURL)
	r := client.R().SetContext(ctx).SetBodyBytes(payload)
	for k, vals := range headers {
		for _, v := range vals {
			r.SetHeader(k, v)
		}
	}

	resp, err := r.Post(targetURL)
	res.LatencyMs = time.Since(start).Milliseconds()

	if err != nil {
		if resp != nil && resp.Response != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		res.OK = false
		res.Error = err.Error()
		if e.health != nil {
			e.health.RecordProbeResult(key.ID, res.Model, false, float64(res.LatencyMs), time.Now())
		}
		return res
	}
	if resp.Response == nil {
		res.OK = false
		res.Error = "nil HTTP response"
		if e.health != nil {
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

	if resp.StatusCode == http.StatusOK && gjson.ValidBytes(body) {
		root := gjson.ParseBytes(body)
		errField := root.Get("error")
		hasEmbeddedErr := (errField.Exists() && errField.Type != gjson.Null) ||
			root.Get("type").String() == "error" ||
			root.Get("status").String() == "failed"
		if !hasEmbeddedErr {
			res.OK = true
			if e.health != nil {
				e.health.RecordProbeResult(key.ID, res.Model, true, float64(res.LatencyMs), time.Now())
			}
			return res
		}
	}

	res.OK = false
	res.Error = extractErrorMessage(body)
	if res.Error == "" {
		res.Error = fmt.Sprintf("上游拨测返回 HTTP %d", resp.StatusCode)
	}
	if e.health != nil {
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

// HealthProbeFunc returns a health.ProbeFunc adapter bound to Engine.ProbeKey
// so cmd/vernier/main.go can wire health.NewProber cleanly.
func (e *Engine) HealthProbeFunc() health.ProbeFunc {
	return func(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) (bool, float64, error) {
		r := e.ProbeKey(ctx, upstream, key, model)
		if !r.OK && r.Error != "" {
			return false, float64(r.LatencyMs), errors.New(r.Error)
		}
		return r.OK, float64(r.LatencyMs), nil
	}
}

func defaultProbeModel(up *domain.Upstream) string {
	if up.ProbeModel != "" {
		return up.ProbeModel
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
		// OpenAI /v1/responses enforces max_output_tokens >= 16 on official endpoints.
		b, _ := json.Marshal(map[string]any{
			"model":             model,
			"max_output_tokens": 16,
			"input":             "hi",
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
