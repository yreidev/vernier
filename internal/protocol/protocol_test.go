package protocol

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/yreidev/vernier/internal/domain"
)

func TestINV_PROTO_01_ZeroLossPassthrough(t *testing.T) {
	raw := []byte(`{
  "model": "claude-sonnet-4",
  "max_tokens": 1024,
  "thinking": {"type": "enabled", "budget_tokens": 2048},
  "system": [{"type": "text", "text": "sys", "cache_control": {"type": "ephemeral", "ttl": "1h"}}],
  "messages": [
    {"role": "assistant", "content": [{"type": "thinking", "thinking": "abc", "signature": "sig_preserved_999"}]},
    {"role": "user", "content": "hi"}
  ],
  "x_vendor_thoughtSignature": "thought_sig_xyz"
}`)

	// Same model -> byte-for-byte identical untouched slice.
	same, err := RewriteModelPassthrough(raw, "claude-sonnet-4", "claude-sonnet-4")
	if err != nil {
		t.Fatalf("RewriteModelPassthrough error: %v", err)
	}
	if !bytes.Equal(same, raw) {
		t.Fatalf("expected byte-for-byte identity when model unchanged")
	}

	// Alias rewrite -> ONLY "model" changes in-place; signatures, cache_control, and unknown fields stay intact.
	rewritten, err := RewriteModelPassthrough(raw, "claude-sonnet-4", "claude-sonnet-4-20250514")
	if err != nil {
		t.Fatalf("RewriteModelPassthrough alias error: %v", err)
	}
	if got := gjson.GetBytes(rewritten, "model").String(); got != "claude-sonnet-4-20250514" {
		t.Fatalf("expected rewritten model claude-sonnet-4-20250514, got %q", got)
	}
	if got := gjson.GetBytes(rewritten, "system.0.cache_control.ttl").String(); got != "1h" {
		t.Fatalf("cache_control lost: %s", rewritten)
	}
	if got := gjson.GetBytes(rewritten, "messages.0.content.0.signature").String(); got != "sig_preserved_999" {
		t.Fatalf("thinking signature lost: %s", rewritten)
	}
	if got := gjson.GetBytes(rewritten, "x_vendor_thoughtSignature").String(); got != "thought_sig_xyz" {
		t.Fatalf("vendor field lost: %s", rewritten)
	}

	// Gemini body without "model" field must not have "model" injected.
	gemRaw := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	gemOut, err := RewriteModelPassthrough(gemRaw, "gemini-2.5-pro", "gemini-2.5-pro-preview")
	if err != nil {
		t.Fatalf("Gemini passthrough error: %v", err)
	}
	if !bytes.Equal(gemOut, gemRaw) {
		t.Fatalf("Gemini body without model field must remain untouched, got %s", gemOut)
	}
}

func TestBuildURLsAndHeaders(t *testing.T) {
	anth := &domain.Upstream{
		Protocol:     domain.ProtocolAnthropic,
		BaseURL:      "https://api.anthropic.com/",
		ExtraHeaders: map[string]string{"x-custom": "1"},
	}
	if got := BuildUpstreamURL(anth, "claude-sonnet-4", "messages", true); got != "https://api.anthropic.com/v1/messages" {
		t.Fatalf("unexpected Anthropic URL: %s", got)
	}
	if got := BuildUpstreamURL(anth, "claude-sonnet-4", "count_tokens", false); got != "https://api.anthropic.com/v1/messages/count_tokens" {
		t.Fatalf("unexpected Anthropic count_tokens URL: %s", got)
	}
	hdr := BuildUpstreamHeaders(anth, "sk-ant-123", http.Header{"Anthropic-Beta": []string{"prompt-caching-2024-07-31"}})
	if hdr.Get("x-api-key") != "sk-ant-123" || hdr.Get("anthropic-version") != DefaultAnthropicVersion || hdr.Get("anthropic-beta") != "prompt-caching-2024-07-31" || hdr.Get("x-custom") != "1" {
		t.Fatalf("unexpected Anthropic headers: %+v", hdr)
	}

	oai := &domain.Upstream{Protocol: domain.ProtocolOpenAIChat, BaseURL: "https://api.openai.com/v1"}
	if got := BuildUpstreamURL(oai, "gpt-5", "chat", false); got != "https://api.openai.com/v1/chat/completions" {
		t.Fatalf("unexpected OpenAI Chat URL: %s", got)
	}
	if got := BuildModelsURL(oai); got != "https://api.openai.com/v1/models" {
		t.Fatalf("unexpected OpenAI models URL: %s", got)
	}
	if got := BuildUpstreamHeaders(oai, "sk-oai-123", nil).Get("Authorization"); got != "Bearer sk-oai-123" {
		t.Fatalf("unexpected OpenAI auth header: %q", got)
	}

	respUp := &domain.Upstream{Protocol: domain.ProtocolOpenAIResponses, BaseURL: "https://api.openai.com"}
	if got := BuildUpstreamURL(respUp, "gpt-5", "responses", true); got != "https://api.openai.com/v1/responses" {
		t.Fatalf("unexpected OpenAI Responses URL: %s", got)
	}

	gem := &domain.Upstream{Protocol: domain.ProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com"}
	if got := BuildUpstreamURL(gem, "models/gemini-2.5-pro", "generate", true); got != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse" {
		t.Fatalf("unexpected Gemini stream URL: %s", got)
	}
	if got := BuildUpstreamURL(gem, "gemini-2.5-flash", "generate", false); got != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("unexpected Gemini non-stream URL: %s", got)
	}
	if got := BuildUpstreamHeaders(gem, "AIza-test", nil).Get("x-goog-api-key"); got != "AIza-test" {
		t.Fatalf("unexpected Gemini auth header: %q", got)
	}

	m, st, op := ParseGeminiModelAction("gemini-2.5-pro:streamGenerateContent")
	if m != "gemini-2.5-pro" || !st || op != "generate" {
		t.Fatalf("unexpected ParseGeminiModelAction: model=%s stream=%v op=%s", m, st, op)
	}
}

func TestINV_PROTO_02_CrossProtocolBridge(t *testing.T) {
	ctx := context.Background()
	b := NewBridge()

	// 1. Anthropic -> OpenAI Chat (request, non-stream response, stream chunk)
	anthReq := []byte(`{"model":"claude-sonnet-4","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"Say hello"}]}`)
	oaiReq, err := b.TranslateRequest(ctx, domain.ProtocolAnthropic, domain.ProtocolOpenAIChat, "gpt-5", anthReq, true)
	if err != nil {
		t.Fatalf("Anthropic->OpenAI TranslateRequest error: %v", err)
	}
	if gjson.GetBytes(oaiReq, "model").String() != "gpt-5" || !gjson.GetBytes(oaiReq, "messages").IsArray() {
		t.Fatalf("unexpected Anthropic->OpenAI request: %s", oaiReq)
	}

	oaiNonStreamResp := []byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"gpt-5","choices":[{"index":0,"message":{"role":"assistant","content":"Hello from OpenAI"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
	anthNonStream, err := b.TranslateNonStreamResponse(ctx, domain.ProtocolOpenAIChat, domain.ProtocolAnthropic, "gpt-5", anthReq, oaiReq, oaiNonStreamResp)
	if err != nil {
		t.Fatalf("OpenAI->Anthropic TranslateNonStreamResponse error: %v", err)
	}
	if !strings.Contains(string(anthNonStream), "Hello from OpenAI") {
		t.Fatalf("expected translated Anthropic non-stream response to contain text, got: %s", anthNonStream)
	}

	var streamParam any
	chunks, err := b.TranslateStreamChunk(ctx, domain.ProtocolOpenAIChat, domain.ProtocolAnthropic, "gpt-5", anthReq, oaiReq,
		[]byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-5","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi!"},"finish_reason":null}]}`),
		&streamParam,
	)
	if err != nil || len(chunks) == 0 {
		t.Fatalf("OpenAI->Anthropic TranslateStreamChunk failed: err=%v chunks=%d", err, len(chunks))
	}
	joined := string(bytes.Join(chunks, nil))
	if !strings.Contains(joined, "content_block_delta") || !strings.Contains(joined, "Hi!") {
		t.Fatalf("expected Anthropic SSE content_block_delta with Hi!, got: %s", joined)
	}

	// 2. OpenAI Chat -> Anthropic (request + stream chunk)
	chatReq := []byte(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"Hello"}]}`)
	claudeReq, err := b.TranslateRequest(ctx, domain.ProtocolOpenAIChat, domain.ProtocolAnthropic, "claude-sonnet-4", chatReq, true)
	if err != nil {
		t.Fatalf("OpenAI->Anthropic TranslateRequest error: %v", err)
	}
	if gjson.GetBytes(claudeReq, "model").String() != "claude-sonnet-4" {
		t.Fatalf("unexpected OpenAI->Anthropic request: %s", claudeReq)
	}
	var c2oParam any
	_, _ = b.TranslateStreamChunk(ctx, domain.ProtocolAnthropic, domain.ProtocolOpenAIChat, "claude-sonnet-4", chatReq, claudeReq,
		[]byte(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":5,"output_tokens":0}}}`),
		&c2oParam,
	)
	oaiChunks, err := b.TranslateStreamChunk(ctx, domain.ProtocolAnthropic, domain.ProtocolOpenAIChat, "claude-sonnet-4", chatReq, claudeReq,
		[]byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"World"}}`),
		&c2oParam,
	)
	if err != nil || len(oaiChunks) == 0 || !strings.Contains(string(oaiChunks[0]), "World") {
		t.Fatalf("Anthropic->OpenAI TranslateStreamChunk failed: err=%v chunks=%q", err, oaiChunks)
	}
	wire := FormatSSEChunk(oaiChunks[0])
	if !bytes.HasPrefix(wire, []byte("data: ")) || !bytes.HasSuffix(wire, []byte("\n\n")) {
		t.Fatalf("expected raw JSON chunk to be wrapped as SSE data frame, got %q", wire)
	}

	// 3. Anthropic -> Gemini (request + stream chunk)
	gemReq, err := b.TranslateRequest(ctx, domain.ProtocolAnthropic, domain.ProtocolGemini, "gemini-2.5-pro", anthReq, true)
	if err != nil {
		t.Fatalf("Anthropic->Gemini TranslateRequest error: %v", err)
	}
	if !gjson.GetBytes(gemReq, "contents").IsArray() {
		t.Fatalf("expected Gemini contents array, got: %s", gemReq)
	}
	var g2cParam any
	gChunks, err := b.TranslateStreamChunk(ctx, domain.ProtocolGemini, domain.ProtocolAnthropic, "gemini-2.5-pro", anthReq, gemReq,
		[]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Hola"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`),
		&g2cParam,
	)
	if err != nil || len(gChunks) == 0 || !strings.Contains(string(bytes.Join(gChunks, nil)), "Hola") {
		t.Fatalf("Gemini->Anthropic TranslateStreamChunk failed: err=%v chunks=%q", err, gChunks)
	}

	// 4. OpenAI Chat -> OpenAI Responses (verifying FormatCodex target resolution)
	respReq, err := b.TranslateRequest(ctx, domain.ProtocolOpenAIChat, domain.ProtocolOpenAIResponses, "gpt-5", chatReq, true)
	if err != nil {
		t.Fatalf("OpenAI Chat -> Responses TranslateRequest error: %v", err)
	}
	if !gjson.GetBytes(respReq, "input").Exists() {
		t.Fatalf("expected OpenAI Responses input field, got: %s", respReq)
	}
}

func TestCountTokensOfflineAndExtractUsage(t *testing.T) {
	shortReq := []byte(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"Hello world"}]}`)
	longReq := []byte(`{"model":"claude-sonnet-4","system":"You are a helpful coding assistant.","messages":[{"role":"user","content":"Please write a complete explanation of hierarchical empirical Bayes estimation with Digamma queueing slowdown."}]}`)

	nShort := CountTokensOffline(shortReq)
	nLong := CountTokensOffline(longReq)
	if nShort <= 0 || nLong <= nShort {
		t.Fatalf("expected positive monotonic offline token counts: short=%d long=%d", nShort, nLong)
	}

	// Anthropic usage + message id
	uAnth := ExtractUsage(domain.ProtocolAnthropic, []byte(`{"type":"message_start","message":{"id":"msg_123","usage":{"input_tokens":100,"cache_read_input_tokens":80,"cache_creation_input_tokens":20,"output_tokens":1}}}`))
	uAnth.Merge(ExtractUsage(domain.ProtocolAnthropic, []byte(`{"type":"message_delta","usage":{"output_tokens":45}}`)))
	if uAnth.ResponseID != "msg_123" || uAnth.InputTokens != 100 || uAnth.OutputTokens != 45 || uAnth.CacheReadTokens != 80 || uAnth.CacheWriteTokens != 20 {
		t.Fatalf("unexpected Anthropic usage: %+v", uAnth)
	}

	// OpenAI Chat usage
	uChat := ExtractUsage(domain.ProtocolOpenAIChat, []byte(`{"id":"chatcmpl-99","usage":{"prompt_tokens":200,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":150}}}`))
	if uChat.ResponseID != "chatcmpl-99" || uChat.InputTokens != 200 || uChat.OutputTokens != 50 || uChat.CacheReadTokens != 150 {
		t.Fatalf("unexpected OpenAI Chat usage: %+v", uChat)
	}

	// OpenAI Responses usage + resp_* id
	uResp := ExtractUsage(domain.ProtocolOpenAIResponses, []byte(`{"type":"response.completed","response":{"id":"resp_xyz789","usage":{"input_tokens":300,"output_tokens":75,"input_tokens_details":{"cached_tokens":250}}}}`))
	if uResp.ResponseID != "resp_xyz789" || uResp.InputTokens != 300 || uResp.OutputTokens != 75 || uResp.CacheReadTokens != 250 {
		t.Fatalf("unexpected OpenAI Responses usage: %+v", uResp)
	}

	// Gemini usage
	uGem := ExtractUsage(domain.ProtocolGemini, []byte(`{"responseId":"gem_1","usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":30,"thoughtsTokenCount":10,"cachedContentTokenCount":90}}`))
	if uGem.ResponseID != "gem_1" || uGem.InputTokens != 120 || uGem.OutputTokens != 40 || uGem.CacheReadTokens != 90 {
		t.Fatalf("unexpected Gemini usage: %+v", uGem)
	}
}

func hasCap(caps []domain.Capability, want domain.Capability) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

func TestInspectRequestShape_AllProtocolsAndCapabilities(t *testing.T) {
	// 1. Anthropic with vision, tools, thinking, web_search, long_context (via estInputTokens)
	anthBody := []byte(`{
		"model": "claude-sonnet-4",
		"max_tokens": 4096,
		"thinking": {"type": "enabled", "budget_tokens": 2048},
		"tools": [
			{"name": "get_weather", "input_schema": {}},
			{"type": "web_search_20250305", "name": "web_search"}
		],
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "SECRET_PROMPT_VALUE_DO_NOT_LEAK"},
				{"type": "image", "source": {"type": "base64", "data": "abc"}}
			]},
			{"role": "assistant", "content": "ok"}
		]
	}`)
	sAnth := InspectRequestShape(domain.ProtocolAnthropic, anthBody, 130000, true)
	if sAnth.BodyBytes != len(anthBody) || sAnth.MessageCount != 2 || !sAnth.Stream {
		t.Fatalf("unexpected Anthropic shape: %+v", sAnth)
	}
	for _, want := range []domain.Capability{
		domain.CapVision, domain.CapTools, domain.CapThinking, domain.CapWebSearch, domain.CapLongContext,
	} {
		if !hasCap(sAnth.Capabilities, want) {
			t.Fatalf("expected capability %s in Anthropic shape, got %v", want, sAnth.Capabilities)
		}
	}
	for _, k := range sAnth.TopLevelKeys {
		if strings.Contains(k, "SECRET_PROMPT_VALUE") {
			t.Fatalf("TopLevelKeys must never contain body content: %v", sAnth.TopLevelKeys)
		}
	}

	// 2. OpenAI Chat with image_url, reasoning_effort, json_schema
	oaiBody := []byte(`{
		"model": "o3",
		"reasoning_effort": "high",
		"response_format": {"type": "json_schema", "json_schema": {"name": "out"}},
		"messages": [
			{"role": "user", "content": [{"type": "image_url", "image_url": {"url": "https://example.com/a.png"}}]}
		]
	}`)
	sOAI := InspectRequestShape(domain.ProtocolOpenAIChat, oaiBody, 500, false)
	if sOAI.MessageCount != 1 || sOAI.Stream {
		t.Fatalf("unexpected OpenAI Chat shape: %+v", sOAI)
	}
	for _, want := range []domain.Capability{domain.CapVision, domain.CapThinking, domain.CapJSONSchema} {
		if !hasCap(sOAI.Capabilities, want) {
			t.Fatalf("expected capability %s in OpenAI Chat shape, got %v", want, sOAI.Capabilities)
		}
	}
	if hasCap(sOAI.Capabilities, domain.CapTools) || hasCap(sOAI.Capabilities, domain.CapLongContext) {
		t.Fatalf("unexpected extra capabilities in OpenAI Chat shape: %v", sOAI.Capabilities)
	}

	// 3. OpenAI Responses with input_image, reasoning, text.format json_schema, web_search_preview
	respBody := []byte(`{
		"model": "gpt-5",
		"reasoning": {"effort": "medium"},
		"text": {"format": {"type": "json_schema", "name": "result"}},
		"tools": [{"type": "web_search_preview"}],
		"input": [
			{"role": "user", "content": [{"type": "input_image", "image_url": "data:image/png;base64,xxx"}]}
		]
	}`)
	sResp := InspectRequestShape(domain.ProtocolOpenAIResponses, respBody, 100, true)
	if sResp.MessageCount != 1 {
		t.Fatalf("expected MessageCount=1 for Responses input array, got %d", sResp.MessageCount)
	}
	for _, want := range []domain.Capability{domain.CapVision, domain.CapTools, domain.CapThinking, domain.CapWebSearch, domain.CapJSONSchema} {
		if !hasCap(sResp.Capabilities, want) {
			t.Fatalf("expected capability %s in Responses shape, got %v", want, sResp.Capabilities)
		}
	}

	// 4. Gemini with inlineData, tools + googleSearch, generationConfig.thinkingConfig + responseSchema
	gemBody := []byte(`{
		"contents": [
			{"role": "user", "parts": [{"inlineData": {"mimeType": "image/png", "data": "abc"}}]}
		],
		"tools": [{"googleSearch": {}}],
		"generationConfig": {
			"thinkingConfig": {"thinkingBudget": 1024},
			"responseSchema": {"type": "OBJECT"}
		}
	}`)
	sGem := InspectRequestShape(domain.ProtocolGemini, gemBody, 200, false)
	if sGem.MessageCount != 1 {
		t.Fatalf("expected MessageCount=1 for Gemini contents, got %d", sGem.MessageCount)
	}
	for _, want := range []domain.Capability{domain.CapVision, domain.CapTools, domain.CapThinking, domain.CapWebSearch, domain.CapJSONSchema} {
		if !hasCap(sGem.Capabilities, want) {
			t.Fatalf("expected capability %s in Gemini shape, got %v", want, sGem.Capabilities)
		}
	}

	// 5. TopLevelKeys capped at 24 and sorted; long_context triggered by rawBody > 450000 bytes
	var sb strings.Builder
	sb.WriteByte('{')
	for i := 0; i < 30; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`"k_`)
		sb.WriteByte(byte('a' + (i / 26)))
		sb.WriteByte(byte('a' + (i % 26)))
		sb.WriteString(`":1`)
	}
	sb.WriteString(`,"pad":"`)
	sb.WriteString(strings.Repeat("x", 450100))
	sb.WriteString(`"}`)
	sBig := InspectRequestShape(domain.ProtocolOpenAIChat, []byte(sb.String()), 100, false)
	if len(sBig.TopLevelKeys) != 24 {
		t.Fatalf("expected TopLevelKeys capped at 24, got %d", len(sBig.TopLevelKeys))
	}
	if !hasCap(sBig.Capabilities, domain.CapLongContext) {
		t.Fatalf("expected long_context for body > 450000 bytes, got %v", sBig.Capabilities)
	}
}

func TestApplyParamOverridesAndHeaderOverrides(t *testing.T) {
	orig := []byte(`{"model":"gpt-5","temperature":0.7,"top_p":0.9,"user":"u1","drop_me":true}`)

	out, err := ApplyParamOverrides(orig, map[string]any{
		"?temperature":    0.2, // exists -> must NOT overwrite
		"?max_tokens":     512, // missing -> must set
		"top_p":           0.5, // unconditional overwrite
		"user":            nil, // nil value -> delete
		"metadata.source": "vernier",
	}, []string{"drop_me"})
	if err != nil {
		t.Fatalf("ApplyParamOverrides error: %v", err)
	}

	if gjson.GetBytes(out, "drop_me").Exists() {
		t.Fatalf("expected drop_me deleted: %s", out)
	}
	if gjson.GetBytes(out, "user").Exists() {
		t.Fatalf("expected user deleted by nil override: %s", out)
	}
	if got := gjson.GetBytes(out, "temperature").Float(); got != 0.7 {
		t.Fatalf("expected ?temperature default to preserve existing 0.7, got %v", got)
	}
	if got := gjson.GetBytes(out, "max_tokens").Int(); got != 512 {
		t.Fatalf("expected ?max_tokens default 512, got %d", got)
	}
	if got := gjson.GetBytes(out, "top_p").Float(); got != 0.5 {
		t.Fatalf("expected top_p overwritten to 0.5, got %v", got)
	}
	if got := gjson.GetBytes(out, "metadata.source").String(); got != "vernier" {
		t.Fatalf("expected nested metadata.source=vernier, got %q", got)
	}
	// Original slice untouched.
	if !gjson.GetBytes(orig, "drop_me").Exists() {
		t.Fatalf("orig body was mutated")
	}

	// Header overrides + wildcard deletes + empty credential protection
	hdr := BuildUpstreamHeaders(&domain.Upstream{
		Protocol: domain.ProtocolOpenAIChat,
		ExtraHeaders: map[string]string{
			"X-Stainless-Lang": "js",
			"X-Stainless-OS":   "Linux",
			"X-Keep":           "yes",
			"X-Remove":         "bye",
		},
	}, "sk-real-secret", nil)
	hdr.Set("x-api-key", "sk-ant-real")

	ApplyHeaderOverrides(hdr, map[string]string{
		"Authorization": "",           // empty credential -> must NOT wipe
		"x-api-key":     "   ",        // blank credential -> must NOT wipe
		"X-Custom":      "override-1", // new header
		"X-Keep":        "updated",
	}, []string{"x-stainless-*", "x-remove"})

	if hdr.Get("X-Stainless-Lang") != "" || hdr.Get("X-Stainless-OS") != "" {
		t.Fatalf("expected x-stainless-* wildcard deleted: %+v", hdr)
	}
	if hdr.Get("X-Remove") != "" {
		t.Fatalf("expected x-remove deleted: %+v", hdr)
	}
	if hdr.Get("Authorization") != "Bearer sk-real-secret" {
		t.Fatalf("empty override must not wipe Authorization, got %q", hdr.Get("Authorization"))
	}
	if hdr.Get("x-api-key") != "sk-ant-real" {
		t.Fatalf("blank override must not wipe x-api-key, got %q", hdr.Get("x-api-key"))
	}
	if hdr.Get("X-Custom") != "override-1" || hdr.Get("X-Keep") != "updated" {
		t.Fatalf("unexpected overridden headers: %+v", hdr)
	}
}

func TestBuildUpstreamURL_MultimodalAndRealtime(t *testing.T) {
	up := &domain.Upstream{Protocol: domain.ProtocolOpenAIChat, BaseURL: "https://api.openai.com"}
	upV1 := &domain.Upstream{Protocol: domain.ProtocolOpenAIChat, BaseURL: "http://127.0.0.1:9000/v1"}

	cases := []struct {
		up    *domain.Upstream
		model string
		op    string
		want  string
	}{
		{up, "text-embedding-3-small", "embeddings", "https://api.openai.com/v1/embeddings"},
		{upV1, "bge-reranker", "rerank", "http://127.0.0.1:9000/v1/rerank"},
		{up, "gpt-image-1", "images_generations", "https://api.openai.com/v1/images/generations"},
		{up, "gpt-image-1", "images_edits", "https://api.openai.com/v1/images/edits"},
		{up, "tts-1", "audio_speech", "https://api.openai.com/v1/audio/speech"},
		{up, "whisper-1", "audio_transcriptions", "https://api.openai.com/v1/audio/transcriptions"},
		{up, "whisper-1", "audio_translations", "https://api.openai.com/v1/audio/translations"},
		{up, "gpt-4o-realtime-preview", "realtime", "wss://api.openai.com/v1/realtime?model=gpt-4o-realtime-preview"},
		{upV1, "gpt-realtime", "realtime", "ws://127.0.0.1:9000/v1/realtime?model=gpt-realtime"},
		{up, "", "realtime", "wss://api.openai.com/v1/realtime"},
	}

	for _, tc := range cases {
		if got := BuildUpstreamURL(tc.up, tc.model, tc.op, false); got != tc.want {
			t.Fatalf("BuildUpstreamURL(op=%s, base=%s) = %q, want %q", tc.op, tc.up.BaseURL, got, tc.want)
		}
	}
}

func TestSanitizeForeignSignatures_AnthropicAndOpenAIResponses(t *testing.T) {
	// 1. Anthropic: strips thinking + redacted_thinking in assistant content, preserves text/tool_use,
	// inserts empty text block if assistant content becomes empty, keeps top-level thinking intact.
	anthRaw := []byte(`{
		"model": "claude-sonnet-4",
		"thinking": {"type": "enabled", "budget_tokens": 4096},
		"messages": [
			{"role": "user", "content": "solve"},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "chain", "signature": "sig_account_A"},
				{"type": "redacted_thinking", "data": "enc_blob"},
				{"type": "text", "text": "Answer 1", "cache_control": {"type": "ephemeral"}}
			]},
			{"role": "user", "content": "more"},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "only thinking", "signature": "sig_only"}
			]},
			{"role": "user", "content": "final"}
		]
	}`)

	anthOut, changed := SanitizeForeignSignatures(domain.ProtocolAnthropic, anthRaw)
	if !changed {
		t.Fatalf("expected Anthropic payload to be sanitized")
	}
	if !gjson.ValidBytes(anthOut) {
		t.Fatalf("sanitized Anthropic payload is invalid JSON: %s", anthOut)
	}
	// Top-level thinking must remain intact!
	if gjson.GetBytes(anthOut, "thinking.type").String() != "enabled" || gjson.GetBytes(anthOut, "thinking.budget_tokens").Int() != 4096 {
		t.Fatalf("top-level thinking config must remain intact: %s", anthOut)
	}
	// First assistant message keeps only the text block with cache_control intact.
	c1 := gjson.GetBytes(anthOut, "messages.1.content").Array()
	if len(c1) != 1 || c1[0].Get("type").String() != "text" || c1[0].Get("text").String() != "Answer 1" || c1[0].Get("cache_control.type").String() != "ephemeral" {
		t.Fatalf("unexpected messages[1].content after sanitization: %s", gjson.GetBytes(anthOut, "messages.1.content").Raw)
	}
	// Second assistant message had only thinking -> replaced with non-empty empty-text placeholder.
	c3 := gjson.GetBytes(anthOut, "messages.3.content").Array()
	if len(c3) != 1 || c3[0].Get("type").String() != "text" || c3[0].Get("text").String() != "" {
		t.Fatalf("expected empty text placeholder when assistant content drained, got: %s", gjson.GetBytes(anthOut, "messages.3.content").Raw)
	}
	// Second run on sanitized payload should be a no-op.
	if _, changedAgain := SanitizeForeignSignatures(domain.ProtocolAnthropic, anthOut); changedAgain {
		t.Fatalf("expected already-sanitized Anthropic payload to report changed=false")
	}

	// 2. OpenAI Responses: removes previous_response_id, encrypted_content in reasoning, and rs_*/msg_* IDs.
	respRaw := []byte(`{
		"model": "gpt-5",
		"previous_response_id": "resp_foreign_123",
		"input": [
			{"id": "rs_abc123", "type": "reasoning", "encrypted_content": "gAAAAAB...", "summary": [{"type": "summary_text", "text": "thought"}]},
			{"id": "msg_xyz789", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "hello"}]},
			{"id": "fc_keep_1", "type": "function_call", "call_id": "call_1", "name": "foo", "arguments": "{}"}
		]
	}`)

	respOut, respChanged := SanitizeForeignSignatures(domain.ProtocolOpenAIResponses, respRaw)
	if !respChanged {
		t.Fatalf("expected OpenAI Responses payload to be sanitized")
	}
	if !gjson.ValidBytes(respOut) {
		t.Fatalf("sanitized OpenAI Responses payload is invalid JSON: %s", respOut)
	}
	if gjson.GetBytes(respOut, "previous_response_id").Exists() {
		t.Fatalf("expected previous_response_id deleted: %s", respOut)
	}
	if gjson.GetBytes(respOut, "input.0.encrypted_content").Exists() || gjson.GetBytes(respOut, "input.0.id").Exists() {
		t.Fatalf("expected reasoning encrypted_content and rs_* id deleted: %s", respOut)
	}
	if gjson.GetBytes(respOut, "input.0.summary.0.text").String() != "thought" {
		t.Fatalf("expected reasoning summary preserved: %s", respOut)
	}
	if gjson.GetBytes(respOut, "input.1.id").Exists() {
		t.Fatalf("expected msg_* id deleted: %s", respOut)
	}
	if gjson.GetBytes(respOut, "input.2.id").String() != "fc_keep_1" {
		t.Fatalf("expected non-rs/msg id preserved: %s", respOut)
	}
	if _, changedAgain := SanitizeForeignSignatures(domain.ProtocolOpenAIResponses, respOut); changedAgain {
		t.Fatalf("expected already-sanitized Responses payload to report changed=false")
	}
}

func TestBridge_TranslateNonStreamResponse_CodexPlainAndWrapped(t *testing.T) {
	b := NewBridge()
	ctx := context.Background()

	plainResp := []byte(`{
		"id": "resp_test_123",
		"object": "response",
		"status": "completed",
		"model": "gpt-5",
		"output": [{
			"id": "msg_1",
			"type": "message",
			"status": "completed",
			"role": "assistant",
			"content": [{"type": "output_text", "text": "PONG"}]
		}],
		"usage": {"input_tokens": 11, "output_tokens": 2, "total_tokens": 13}
	}`)
	wrappedResp := []byte(`{"type":"response.completed","response":` + string(plainResp) + `}`)
	incompletePlainResp := []byte(`{
		"id": "resp_test_inc",
		"object": "response",
		"status": "incomplete",
		"incomplete_details": {"reason": "max_output_tokens"},
		"model": "gpt-5",
		"output": [{
			"id": "msg_2",
			"type": "message",
			"status": "incomplete",
			"role": "assistant",
			"content": [{"type": "output_text", "text": "PARTIAL"}]
		}],
		"usage": {"input_tokens": 7, "output_tokens": 3, "total_tokens": 10}
	}`)

	cases := []struct {
		name      string
		inbound   domain.Protocol
		origReq   []byte
		payload   []byte
		checkJSON func(t *testing.T, out []byte)
	}{
		{
			name:    "OpenAIChat_plain",
			inbound: domain.ProtocolOpenAIChat,
			origReq: []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"Reply PONG"}]}`),
			payload: plainResp,
			checkJSON: func(t *testing.T, out []byte) {
				t.Helper()
				if got := gjson.GetBytes(out, "choices.0.message.content").String(); got != "PONG" {
					t.Fatalf("expected choices[0].message.content=PONG, got %q body=%s", got, out)
				}
				if got := gjson.GetBytes(out, "usage.total_tokens").Int(); got != 13 {
					t.Fatalf("expected usage.total_tokens=13, got %d body=%s", got, out)
				}
			},
		},
		{
			name:    "OpenAIChat_wrapped",
			inbound: domain.ProtocolOpenAIChat,
			origReq: []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"Reply PONG"}]}`),
			payload: wrappedResp,
			checkJSON: func(t *testing.T, out []byte) {
				t.Helper()
				if got := gjson.GetBytes(out, "choices.0.message.content").String(); got != "PONG" {
					t.Fatalf("expected choices[0].message.content=PONG, got %q body=%s", got, out)
				}
			},
		},
		{
			name:    "OpenAIChat_incomplete_plain",
			inbound: domain.ProtocolOpenAIChat,
			origReq: []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"Reply"}]}`),
			payload: incompletePlainResp,
			checkJSON: func(t *testing.T, out []byte) {
				t.Helper()
				if got := gjson.GetBytes(out, "choices.0.message.content").String(); got != "PARTIAL" {
					t.Fatalf("expected choices[0].message.content=PARTIAL, got %q body=%s", got, out)
				}
			},
		},
		{
			name:    "Anthropic_plain",
			inbound: domain.ProtocolAnthropic,
			origReq: []byte(`{"model":"gpt-5","max_tokens":64,"messages":[{"role":"user","content":"Reply PONG"}]}`),
			payload: plainResp,
			checkJSON: func(t *testing.T, out []byte) {
				t.Helper()
				if got := gjson.GetBytes(out, "type").String(); got != "message" {
					t.Fatalf("expected Anthropic type=message, got %q body=%s", got, out)
				}
				if got := gjson.GetBytes(out, "content.0.text").String(); got != "PONG" {
					t.Fatalf("expected Anthropic content[0].text=PONG, got %q body=%s", got, out)
				}
			},
		},
		{
			name:    "Anthropic_wrapped",
			inbound: domain.ProtocolAnthropic,
			origReq: []byte(`{"model":"gpt-5","max_tokens":64,"messages":[{"role":"user","content":"Reply PONG"}]}`),
			payload: wrappedResp,
			checkJSON: func(t *testing.T, out []byte) {
				t.Helper()
				if got := gjson.GetBytes(out, "content.0.text").String(); got != "PONG" {
					t.Fatalf("expected Anthropic content[0].text=PONG, got %q body=%s", got, out)
				}
			},
		},
		{
			name:    "Gemini_plain",
			inbound: domain.ProtocolGemini,
			origReq: []byte(`{"contents":[{"role":"user","parts":[{"text":"Reply PONG"}]}]}`),
			payload: plainResp,
			checkJSON: func(t *testing.T, out []byte) {
				t.Helper()
				if got := gjson.GetBytes(out, "candidates.0.content.parts.0.text").String(); got != "PONG" {
					t.Fatalf("expected Gemini candidates[0].content.parts[0].text=PONG, got %q body=%s", got, out)
				}
			},
		},
		{
			name:    "Gemini_wrapped",
			inbound: domain.ProtocolGemini,
			origReq: []byte(`{"contents":[{"role":"user","parts":[{"text":"Reply PONG"}]}]}`),
			payload: wrappedResp,
			checkJSON: func(t *testing.T, out []byte) {
				t.Helper()
				if got := gjson.GetBytes(out, "candidates.0.content.parts.0.text").String(); got != "PONG" {
					t.Fatalf("expected Gemini candidates[0].content.parts[0].text=PONG, got %q body=%s", got, out)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transReq, err := b.TranslateRequest(ctx, tc.inbound, domain.ProtocolOpenAIResponses, "gpt-5", tc.origReq, true)
			if err != nil {
				t.Fatalf("TranslateRequest(%s) error: %v", tc.inbound, err)
			}
			out, err := b.TranslateNonStreamResponse(ctx, domain.ProtocolOpenAIResponses, tc.inbound, "gpt-5", tc.origReq, transReq, tc.payload)
			if err != nil {
				t.Fatalf("TranslateNonStreamResponse(%s) error: %v", tc.inbound, err)
			}
			if len(out) == 0 || !gjson.ValidBytes(out) {
				t.Fatalf("expected valid non-empty JSON translation, got %q", out)
			}
			tc.checkJSON(t, out)
		})
	}

	// Untranslatable payload must fail loudly instead of returning empty bytes without error.
	chatReq := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`)
	transReq, err := b.TranslateRequest(ctx, domain.ProtocolOpenAIChat, domain.ProtocolOpenAIResponses, "gpt-5", chatReq, true)
	if err != nil {
		t.Fatalf("TranslateRequest error: %v", err)
	}
	if out, err := b.TranslateNonStreamResponse(ctx, domain.ProtocolOpenAIResponses, domain.ProtocolOpenAIChat, "gpt-5", chatReq, transReq, []byte(`{"unexpected":true}`)); err == nil || len(out) > 0 {
		t.Fatalf("expected explicit error for untranslatable Codex payload, got err=%v out=%q", err, out)
	}
}
