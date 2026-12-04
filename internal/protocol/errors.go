package protocol

import (
	"encoding/json"
	"net/http"

	"github.com/yreidev/vernier/internal/domain"
)

// WriteError writes a protocol-native JSON error response for OpenAI, Anthropic, or Gemini clients.
func WriteError(w http.ResponseWriter, proto domain.Protocol, status int, errType, message string) {
	if w == nil {
		return
	}
	if errType == "" {
		errType = "api_error"
	}
	if message == "" {
		message = http.StatusText(status)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	switch proto {
	case domain.ProtocolAnthropic:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    errType,
				"message": message,
			},
		})
	case domain.ProtocolGemini:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    status,
				"message": message,
				"status":  GeminiStatusFromHTTP(status),
			},
		})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": message,
				"type":    errType,
				"code":    errType,
			},
		})
	}
}

// GeminiStatusFromHTTP maps an HTTP status code to the canonical Google RPC status name.
func GeminiStatusFromHTTP(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	default:
		return "UNAVAILABLE"
	}
}
