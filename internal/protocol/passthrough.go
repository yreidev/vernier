package protocol

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	DefaultAnthropicVersion = "2023-06-01"
)

// RewriteModelPassthrough performs zero-loss isomorphic request rewriting (INV-PROTO-01).
// It ONLY mutates the top-level "model" field in-place via sjson.SetBytes when
// upstreamModel differs from requestedModel (or the JSON body's existing model field).
// All unknown or vendor-specific fields (cache_control, thinking signatures, reasoning,
// thoughtSignature, etc.) remain byte-for-byte untouched.
func RewriteModelPassthrough(rawBody []byte, requestedModel, upstreamModel string) ([]byte, error) {
	if len(rawBody) == 0 || upstreamModel == "" {
		return rawBody, nil
	}
	existing := gjson.GetBytes(rawBody, "model")
	if !existing.Exists() {
		// e.g. Gemini requests carry model in URL path rather than JSON body.
		return rawBody, nil
	}
	if upstreamModel == requestedModel && existing.String() == upstreamModel {
		return rawBody, nil
	}
	if existing.String() == upstreamModel {
		return rawBody, nil
	}
	return sjson.SetBytes(rawBody, "model", upstreamModel)
}

// BuildUpstreamURL builds the target upstream HTTP or WebSocket endpoint URL for each protocol.
// operation supports "messages", "count_tokens", "chat", "responses", "generate",
// "embeddings", "rerank", "images_generations", "images_edits",
// "audio_speech", "audio_transcriptions", "audio_translations", and "realtime".
func BuildUpstreamURL(upstream *domain.Upstream, upstreamModel, operation string, stream bool) string {
	base := ""
	proto := domain.ProtocolOpenAIChat
	if upstream != nil {
		base = strings.TrimRight(strings.TrimSpace(upstream.BaseURL), "/")
		proto = upstream.Protocol
	}

	switch operation {
	case "embeddings":
		return joinV1Path(base, "/v1/embeddings")
	case "rerank":
		return joinV1Path(base, "/v1/rerank")
	case "images_generations":
		return joinV1Path(base, "/v1/images/generations")
	case "images_edits":
		return joinV1Path(base, "/v1/images/edits")
	case "audio_speech":
		return joinV1Path(base, "/v1/audio/speech")
	case "audio_transcriptions":
		return joinV1Path(base, "/v1/audio/transcriptions")
	case "audio_translations":
		return joinV1Path(base, "/v1/audio/translations")
	case "realtime":
		wsBase := toWebSocketBaseURL(base)
		endpoint := joinV1Path(wsBase, "/v1/realtime")
		if model := strings.TrimSpace(upstreamModel); model != "" {
			sep := "?"
			if strings.Contains(endpoint, "?") {
				sep = "&"
			}
			endpoint += sep + "model=" + url.QueryEscape(model)
		}
		return endpoint
	}

	switch proto {
	case domain.ProtocolAnthropic:
		path := "/v1/messages"
		if operation == "count_tokens" {
			path = "/v1/messages/count_tokens"
		}
		return joinV1Path(base, path)

	case domain.ProtocolOpenAIChat:
		return joinV1Path(base, "/v1/chat/completions")

	case domain.ProtocolOpenAIResponses:
		return joinV1Path(base, "/v1/responses")

	case domain.ProtocolGemini:
		model := strings.TrimPrefix(strings.TrimSpace(upstreamModel), "models/")
		escapedModel := url.PathEscape(model)
		action := "generateContent"
		query := ""
		if operation == "count_tokens" {
			action = "countTokens"
		} else if stream {
			action = "streamGenerateContent"
			query = "?alt=sse"
		}
		prefix := "/v1beta"
		if strings.HasSuffix(base, "/v1beta") {
			prefix = ""
		}
		return base + prefix + "/models/" + escapedModel + ":" + action + query

	default:
		return base
	}
}

func joinV1Path(base, v1Path string) string {
	if strings.HasSuffix(base, "/v1") {
		return base + strings.TrimPrefix(v1Path, "/v1")
	}
	return base + v1Path
}

func toWebSocketBaseURL(base string) string {
	lower := strings.ToLower(base)
	switch {
	case strings.HasPrefix(lower, "https://"):
		return "wss://" + base[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		return "ws://" + base[len("http://"):]
	default:
		return base
	}
}

// BuildModelsURL builds the upstream model discovery endpoint URL (/v1/models or /v1beta/models).
func BuildModelsURL(upstream *domain.Upstream) string {
	if upstream == nil {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(upstream.BaseURL), "/")
	switch upstream.Protocol {
	case domain.ProtocolGemini:
		if strings.HasSuffix(base, "/v1beta") {
			return base + "/models"
		}
		return base + "/v1beta/models"
	default:
		if strings.HasSuffix(base, "/v1") {
			return base + "/models"
		}
		return base + "/v1/models"
	}
}

// BuildUpstreamHeaders constructs protocol-appropriate headers and authentication credentials
// for an upstream request, applying ExtraHeaders and safe passthrough headers.
func BuildUpstreamHeaders(upstream *domain.Upstream, secret string, inboundHeaders http.Header) http.Header {
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")

	proto := domain.ProtocolOpenAIChat
	if upstream != nil {
		proto = upstream.Protocol
	}

	// Pass through selected protocol-specific feature headers from inbound requests.
	if inboundHeaders != nil && proto == domain.ProtocolAnthropic {
		if v := inboundHeaders.Get("anthropic-beta"); v != "" {
			hdr.Set("anthropic-beta", v)
		}
		if v := inboundHeaders.Get("anthropic-version"); v != "" {
			hdr.Set("anthropic-version", v)
		}
	}

	// Apply upstream-configured static extra headers.
	if upstream != nil {
		for k, v := range upstream.ExtraHeaders {
			if strings.TrimSpace(k) == "" {
				continue
			}
			hdr.Set(k, v)
		}
	}

	// Ensure Anthropic version default is always present for Anthropic upstreams.
	if proto == domain.ProtocolAnthropic && hdr.Get("anthropic-version") == "" {
		hdr.Set("anthropic-version", DefaultAnthropicVersion)
	}

	// Apply upstream credential using custom AuthHeader override or protocol defaults.
	if secret != "" {
		authHeader := ""
		if upstream != nil {
			authHeader = strings.TrimSpace(upstream.AuthHeader)
		}
		if authHeader != "" {
			if strings.EqualFold(authHeader, "Authorization") {
				hdr.Set("Authorization", formatBearer(secret))
			} else {
				hdr.Set(authHeader, secret)
			}
		} else {
			switch proto {
			case domain.ProtocolAnthropic:
				hdr.Set("x-api-key", secret)
			case domain.ProtocolOpenAIChat, domain.ProtocolOpenAIResponses:
				hdr.Set("Authorization", formatBearer(secret))
			case domain.ProtocolGemini:
				hdr.Set("x-goog-api-key", secret)
			default:
				hdr.Set("Authorization", formatBearer(secret))
			}
		}
	}

	return hdr
}

// ParseGeminiModelAction parses "{model}:{action}" path segments such as
// "gemini-2.5-pro:streamGenerateContent" or "gemini-2.5-flash:generateContent".
func ParseGeminiModelAction(modelAction string) (model string, stream bool, operation string) {
	s := strings.TrimPrefix(strings.TrimSpace(modelAction), "/")
	s = strings.TrimPrefix(s, "models/")
	if idx := strings.LastIndex(s, ":"); idx >= 0 {
		model = s[:idx]
		action := s[idx+1:]
		switch action {
		case "streamGenerateContent":
			return model, true, "generate"
		case "countTokens":
			return model, false, "count_tokens"
		default:
			return model, false, "generate"
		}
	}
	return s, false, "generate"
}

func formatBearer(secret string) string {
	if strings.HasPrefix(strings.ToLower(secret), "bearer ") {
		return secret
	}
	return "Bearer " + secret
}
