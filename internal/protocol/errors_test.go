package protocol

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yreidev/vernier/internal/domain"
)

func TestWriteError_FormatsAllProtocols(t *testing.T) {
	// Nil ResponseWriter must not panic.
	WriteError(nil, domain.ProtocolOpenAIChat, http.StatusBadGateway, "", "")

	t.Run("anthropic", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, domain.ProtocolAnthropic, http.StatusTooManyRequests, "rate_limit_error", "slow down")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
		var body struct {
			Type  string `json:"type"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Type != "error" || body.Error.Type != "rate_limit_error" || body.Error.Message != "slow down" {
			t.Fatalf("unexpected anthropic payload: %+v", body)
		}
	})

	t.Run("gemini", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, domain.ProtocolGemini, http.StatusTooManyRequests, "rate_limit_error", "quota exhausted")
		var body struct {
			Error struct {
				Code    int    `json:"code"`
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error.Code != 429 || body.Error.Status != "RESOURCE_EXHAUSTED" || body.Error.Message != "quota exhausted" {
			t.Fatalf("unexpected gemini payload: %+v", body)
		}
	})

	t.Run("openai", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, domain.ProtocolOpenAIResponses, http.StatusBadGateway, "", "")
		var body struct {
			Error struct {
				Type    string `json:"type"`
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error.Type != "api_error" || body.Error.Code != "api_error" || body.Error.Message != "Bad Gateway" {
			t.Fatalf("unexpected openai payload: %+v", body)
		}
	})
}
