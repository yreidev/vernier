package protocol

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"

	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator/builtin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"github.com/tiktoken-go/tokenizer"

	"github.com/yreidev/vernier/internal/domain"
)

// UsageInfo holds token accounting and provider response ID extracted from
// either non-streaming JSON payloads or streaming SSE event data.
type UsageInfo struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ResponseID       string
}

// Merge merges non-zero/newer token and response ID observations across stream chunks.
func (u *UsageInfo) Merge(other UsageInfo) {
	if other.InputTokens > u.InputTokens {
		u.InputTokens = other.InputTokens
	}
	if other.OutputTokens > u.OutputTokens {
		u.OutputTokens = other.OutputTokens
	}
	if other.CacheReadTokens > u.CacheReadTokens {
		u.CacheReadTokens = other.CacheReadTokens
	}
	if other.CacheWriteTokens > u.CacheWriteTokens {
		u.CacheWriteTokens = other.CacheWriteTokens
	}
	if other.ResponseID != "" {
		u.ResponseID = other.ResponseID
	}
}

// Bridge encapsulates CLIProxyAPI/v8 built-in protocol translation pipelines
// for bidirectional request, non-stream response, and SSE stream chunk conversion
// across Anthropic, OpenAI Chat, OpenAI Responses, and Gemini.
type Bridge struct {
	pipeline *sdktranslator.Pipeline
	registry *sdktranslator.Registry
}

// NewBridge creates a Bridge backed by CLIProxyAPI/v8 builtin.Pipeline().
func NewBridge() *Bridge {
	return &Bridge{
		pipeline: builtin.Pipeline(),
		registry: builtin.Registry(),
	}
}

// ToSDKFormat maps domain.Protocol to CLIProxyAPI sdktranslator.Format.
func ToSDKFormat(p domain.Protocol) sdktranslator.Format {
	switch p {
	case domain.ProtocolOpenAIChat:
		return sdktranslator.FormatOpenAI
	case domain.ProtocolOpenAIResponses:
		return sdktranslator.FormatOpenAIResponse
	case domain.ProtocolAnthropic:
		return sdktranslator.FormatClaude
	case domain.ProtocolGemini:
		return sdktranslator.FormatGemini
	default:
		return sdktranslator.FormatOpenAI
	}
}

func (b *Bridge) resolveFormatPair(inbound, upstream domain.Protocol) (inboundFmt, upstreamFmt sdktranslator.Format) {
	inboundFmt = ToSDKFormat(inbound)
	upstreamFmt = ToSDKFormat(upstream)
	// CLIProxyAPI registers OpenAI Responses upstream target transforms under FormatCodex
	// (while inbound Responses requests use FormatOpenAIResponse).
	if inboundFmt != upstreamFmt &&
		upstreamFmt == sdktranslator.FormatOpenAIResponse &&
		!b.registry.HasRequestTransformer(inboundFmt, upstreamFmt) &&
		b.registry.HasRequestTransformer(inboundFmt, sdktranslator.FormatCodex) {
		upstreamFmt = sdktranslator.FormatCodex
	}
	return inboundFmt, upstreamFmt
}

// TranslateRequest converts a request body from inbound to upstream protocol (INV-PROTO-02).
// When inbound == upstream, it falls back to zero-loss passthrough rewriting (INV-PROTO-01).
func (b *Bridge) TranslateRequest(ctx context.Context, inbound, upstream domain.Protocol, upstreamModel string, rawBody []byte, stream bool) ([]byte, error) {
	if inbound == upstream {
		return RewriteModelPassthrough(rawBody, gjson.GetBytes(rawBody, "model").String(), upstreamModel)
	}
	fromFmt, toFmt := b.resolveFormatPair(inbound, upstream)
	env, err := b.pipeline.TranslateRequest(ctx, fromFmt, toFmt, sdktranslator.RequestEnvelope{
		Format: fromFmt,
		Model:  upstreamModel,
		Stream: stream,
		Body:   rawBody,
	})
	if err != nil {
		return nil, err
	}
	if env.Err != nil {
		return nil, env.Err
	}
	if len(env.Body) == 0 {
		return nil, fmt.Errorf("protocol bridge: empty translated request from %s to %s", inbound, upstream)
	}
	return env.Body, nil
}

// TranslateNonStreamResponse translates a non-streaming response body from upstream back to inbound protocol.
func (b *Bridge) TranslateNonStreamResponse(ctx context.Context, upstream, inbound domain.Protocol, model string, originalReq, translatedReq, respBody []byte) ([]byte, error) {
	if upstream == inbound {
		return respBody, nil
	}
	inboundFmt, upstreamFmt := b.resolveFormatPair(inbound, upstream)
	body := respBody
	// CLIProxyAPI's FormatCodex non-stream translators expect an SSE-style wrapper
	// `{"type":"response.completed"|"response.incomplete","response":{...}}`.
	// Direct /v1/responses upstreams omit that wrapper, so synthesize it before translating.
	if upstreamFmt == sdktranslator.FormatCodex {
		root := gjson.ParseBytes(respBody)
		if root.Get("type").String() == "" && (root.Get("object").String() == "response" || root.Get("output").IsArray()) {
			evType := "response.completed"
			if root.Get("status").String() == "incomplete" {
				evType = "response.incomplete"
			}
			wrapped, wErr := sjson.SetBytes([]byte("{}"), "type", evType)
			if wErr != nil {
				return nil, fmt.Errorf("protocol bridge: wrap codex non-stream type: %w", wErr)
			}
			wrapped, wErr = sjson.SetRawBytes(wrapped, "response", bytes.TrimSpace(respBody))
			if wErr != nil {
				return nil, fmt.Errorf("protocol bridge: wrap codex non-stream body: %w", wErr)
			}
			body = wrapped
		}
	}
	var param any
	env, err := b.pipeline.TranslateResponse(ctx, upstreamFmt, inboundFmt, sdktranslator.ResponseEnvelope{
		Format: upstreamFmt,
		Model:  model,
		Stream: false,
		Body:   body,
	}, originalReq, translatedReq, &param)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(env.Body)) == 0 {
		return nil, fmt.Errorf("protocol bridge: empty translated non-stream response from %s to %s", upstream, inbound)
	}
	return env.Body, nil
}

// TranslateStreamChunk translates a single upstream SSE event data payload into zero or more
// target-protocol chunks. Callers should maintain one `var param any` per stream.
func (b *Bridge) TranslateStreamChunk(ctx context.Context, upstream, inbound domain.Protocol, model string, originalReq, translatedReq, eventData []byte, param *any) ([][]byte, error) {
	if upstream == inbound {
		if len(eventData) == 0 {
			return nil, nil
		}
		return [][]byte{eventData}, nil
	}
	if param == nil {
		var local any
		param = &local
	}
	inboundFmt, upstreamFmt := b.resolveFormatPair(inbound, upstream)

	payload := bytes.TrimSpace(eventData)
	if len(payload) == 0 {
		return nil, nil
	}
	// CLIProxyAPI translators for Claude / OpenAI / Codex expect "data: ..." prefix,
	// whereas Gemini translators parse raw JSON (or "[DONE]") directly.
	if upstream == domain.ProtocolGemini {
		if bytes.HasPrefix(payload, []byte("data:")) {
			payload = bytes.TrimSpace(payload[5:])
		}
	} else {
		if !bytes.HasPrefix(payload, []byte("data:")) {
			prefixed := make([]byte, 0, len(payload)+6)
			prefixed = append(prefixed, "data: "...)
			prefixed = append(prefixed, payload...)
			payload = prefixed
		}
	}

	env, err := b.pipeline.TranslateResponse(ctx, upstreamFmt, inboundFmt, sdktranslator.ResponseEnvelope{
		Format: upstreamFmt,
		Model:  model,
		Stream: true,
		Body:   payload,
	}, originalReq, translatedReq, param)
	if err != nil {
		return nil, err
	}
	return env.Chunks, nil
}

// FormatSSEChunk formats a translated chunk into a complete wire-ready SSE frame ending with "\n\n".
// Translators targeting Claude/Responses often return already-framed "event: ...\ndata: ...\n\n" blocks,
// while translators targeting OpenAI Chat/Gemini return raw JSON payloads.
func FormatSSEChunk(chunk []byte) []byte {
	trimmed := bytes.TrimSpace(chunk)
	if len(trimmed) == 0 {
		return nil
	}
	if bytes.HasPrefix(trimmed, []byte("event:")) ||
		bytes.HasPrefix(trimmed, []byte("data:")) ||
		bytes.HasPrefix(trimmed, []byte(":")) {
		out := make([]byte, 0, len(trimmed)+2)
		out = append(out, trimmed...)
		out = append(out, '\n', '\n')
		return out
	}
	out := make([]byte, 0, len(trimmed)+8)
	out = append(out, "data: "...)
	out = append(out, trimmed...)
	out = append(out, '\n', '\n')
	return out
}

// ExtractUsage parses token usage counts and response ID from a JSON payload (non-stream or SSE data).
func ExtractUsage(proto domain.Protocol, payload []byte) UsageInfo {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return UsageInfo{}
	}
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		trimmed = bytes.TrimSpace(trimmed[5:])
	}
	if !gjson.ValidBytes(trimmed) {
		return UsageInfo{}
	}

	root := gjson.ParseBytes(trimmed)
	var u UsageInfo

	switch proto {
	case domain.ProtocolAnthropic:
		if id := root.Get("message.id").String(); id != "" {
			u.ResponseID = id
		} else if id := root.Get("id").String(); id != "" {
			u.ResponseID = id
		}
		if msgUsage := root.Get("message.usage"); msgUsage.Exists() {
			u.InputTokens = maxInt64(u.InputTokens, msgUsage.Get("input_tokens").Int())
			u.OutputTokens = maxInt64(u.OutputTokens, msgUsage.Get("output_tokens").Int())
			u.CacheReadTokens = maxInt64(u.CacheReadTokens, msgUsage.Get("cache_read_input_tokens").Int())
			u.CacheWriteTokens = maxInt64(u.CacheWriteTokens, msgUsage.Get("cache_creation_input_tokens").Int())
		}
		if usage := root.Get("usage"); usage.Exists() {
			u.InputTokens = maxInt64(u.InputTokens, usage.Get("input_tokens").Int())
			u.OutputTokens = maxInt64(u.OutputTokens, usage.Get("output_tokens").Int())
			u.CacheReadTokens = maxInt64(u.CacheReadTokens, usage.Get("cache_read_input_tokens").Int())
			u.CacheWriteTokens = maxInt64(u.CacheWriteTokens, usage.Get("cache_creation_input_tokens").Int())
		}

	case domain.ProtocolOpenAIChat:
		if id := root.Get("id").String(); id != "" {
			u.ResponseID = id
		}
		if usage := root.Get("usage"); usage.Exists() {
			u.InputTokens = usage.Get("prompt_tokens").Int()
			u.OutputTokens = usage.Get("completion_tokens").Int()
			u.CacheReadTokens = usage.Get("prompt_tokens_details.cached_tokens").Int()
			if cw := usage.Get("prompt_tokens_details.cache_write_tokens").Int(); cw > 0 {
				u.CacheWriteTokens = cw
			} else if cw := usage.Get("prompt_tokens_details.cache_creation_tokens").Int(); cw > 0 {
				u.CacheWriteTokens = cw
			} else if cw := usage.Get("prompt_tokens_details.cached_creation_tokens").Int(); cw > 0 {
				u.CacheWriteTokens = cw
			}
		}

	case domain.ProtocolOpenAIResponses:
		if id := root.Get("response.id").String(); id != "" {
			u.ResponseID = id
		} else if id := root.Get("id").String(); strings.HasPrefix(id, "resp_") || root.Get("object").String() == "response" {
			u.ResponseID = id
		}
		usage := root.Get("response.usage")
		if !usage.Exists() {
			usage = root.Get("usage")
		}
		if usage.Exists() {
			u.InputTokens = usage.Get("input_tokens").Int()
			u.OutputTokens = usage.Get("output_tokens").Int()
			u.CacheReadTokens = usage.Get("input_tokens_details.cached_tokens").Int()
			if cw := usage.Get("input_tokens_details.cache_creation_tokens").Int(); cw > 0 {
				u.CacheWriteTokens = cw
			} else if cw := usage.Get("input_tokens_details.cache_write_tokens").Int(); cw > 0 {
				u.CacheWriteTokens = cw
			}
		}

	case domain.ProtocolGemini:
		if id := root.Get("responseId").String(); id != "" {
			u.ResponseID = id
		}
		if um := root.Get("usageMetadata"); um.Exists() {
			u.InputTokens = um.Get("promptTokenCount").Int()
			u.OutputTokens = um.Get("candidatesTokenCount").Int() + um.Get("thoughtsTokenCount").Int()
			u.CacheReadTokens = um.Get("cachedContentTokenCount").Int()
		}
	}

	return u
}

var (
	offlineCodecOnce sync.Once
	offlineCodec     tokenizer.Codec
)

func getOfflineCodec() tokenizer.Codec {
	offlineCodecOnce.Do(func() {
		if c, err := tokenizer.Get(tokenizer.O200kBase); err == nil {
			offlineCodec = c
			return
		}
		if c, err := tokenizer.Get(tokenizer.Cl100kBase); err == nil {
			offlineCodec = c
		}
	})
	return offlineCodec
}

// CountTokensOffline estimates input tokens locally using tiktoken-go/tokenizer (o200k_base),
// used as an offline fallback for POST /v1/messages/count_tokens and pre-routing token estimation.
func CountTokensOffline(rawBody []byte) int {
	if len(bytes.TrimSpace(rawBody)) == 0 {
		return 0
	}

	codec := getOfflineCodec()
	countStr := func(s string) int {
		if s == "" {
			return 0
		}
		if codec != nil {
			if n, err := codec.Count(s); err == nil {
				return n
			}
		}
		// Fallback heuristic (~4 chars/token) if codec failed to initialize.
		return (len(s) + 3) / 4
	}

	if !gjson.ValidBytes(rawBody) {
		return maxInt(1, countStr(string(rawBody)))
	}

	root := gjson.ParseBytes(rawBody)
	total := 0

	// 1. System / instructions
	if sys := root.Get("system"); sys.Exists() {
		total += countJSONContent(sys, countStr) + 3
	}
	if instr := root.Get("instructions"); instr.Exists() && instr.String() != "" {
		total += countStr(instr.String()) + 3
	}

	// 2. Anthropic / OpenAI Chat messages
	if msgs := root.Get("messages"); msgs.IsArray() {
		msgs.ForEach(func(_, m gjson.Result) bool {
			total += 3 // per-message framing overhead
			total += countStr(m.Get("role").String())
			total += countJSONContent(m.Get("content"), countStr)
			if tc := m.Get("tool_calls"); tc.Exists() {
				total += countStr(tc.Raw)
			}
			return true
		})
	}

	// 3. OpenAI Responses input
	if inp := root.Get("input"); inp.Exists() {
		if inp.Type == gjson.String {
			total += countStr(inp.String()) + 3
		} else if inp.IsArray() {
			inp.ForEach(func(_, item gjson.Result) bool {
				total += 3
				if item.Type == gjson.String {
					total += countStr(item.String())
				} else {
					total += countStr(item.Get("role").String())
					total += countJSONContent(item.Get("content"), countStr)
					if args := item.Get("arguments"); args.Exists() {
						total += countStr(args.String())
					}
					if out := item.Get("output"); out.Exists() {
						total += countJSONContent(out, countStr)
					}
				}
				return true
			})
		}
	}

	// 4. Gemini contents / systemInstruction
	if sysInstr := root.Get("systemInstruction"); sysInstr.Exists() {
		total += countJSONContent(sysInstr.Get("parts"), countStr) + 3
	}
	if contents := root.Get("contents"); contents.IsArray() {
		contents.ForEach(func(_, item gjson.Result) bool {
			total += 3
			total += countStr(item.Get("role").String())
			total += countJSONContent(item.Get("parts"), countStr)
			return true
		})
	}

	// 5. Tools definitions
	if tools := root.Get("tools"); tools.IsArray() && len(tools.Array()) > 0 {
		total += countStr(tools.Raw)
	}

	if total == 0 {
		total = countStr(string(rawBody))
	}
	if total < 1 {
		total = 1
	}
	return total
}

func countJSONContent(val gjson.Result, countStr func(string) int) int {
	if !val.Exists() {
		return 0
	}
	if val.Type == gjson.String {
		return countStr(val.String())
	}
	if val.IsArray() {
		sum := 0
		val.ForEach(func(_, elem gjson.Result) bool {
			if elem.Type == gjson.String {
				sum += countStr(elem.String())
				return true
			}
			if txt := elem.Get("text"); txt.Exists() && txt.Type == gjson.String {
				sum += countStr(txt.String())
			}
			if thinking := elem.Get("thinking"); thinking.Exists() && thinking.Type == gjson.String {
				sum += countStr(thinking.String())
			}
			if nested := elem.Get("content"); nested.Exists() {
				sum += countJSONContent(nested, countStr)
			}
			if input := elem.Get("input"); input.Exists() {
				sum += countStr(input.Raw)
			}
			if fc := elem.Get("functionCall"); fc.Exists() {
				sum += countStr(fc.Raw)
			}
			if fr := elem.Get("functionResponse"); fr.Exists() {
				sum += countStr(fr.Raw)
			}
			return true
		})
		return sum
	}
	return countStr(val.Raw)
}

func maxInt64(a, b int64) int64 {
	if b > a {
		return b
	}
	return a
}

func maxInt(a, b int) int {
	if b > a {
		return b
	}
	return a
}
