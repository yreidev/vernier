package domain

import (
	"net/http"
	"net/url"
	"time"
)

// ExecRequest carries all validated data-plane request context into the execution engine.
type ExecRequest struct {
	RequestID            string
	ClientKey            *ClientKey
	ClientAgent          string
	Group                *RouteGroup
	InboundProtocol      Protocol
	Operation            string // "messages" | "count_tokens" | "chat" | "responses" | "generate"
	RequestedModel       string
	Stream               bool
	GeminiAction         string
	RawBody              []byte
	Headers              http.Header
	Candidates           []Candidate
	AffinityLookup       AffinityLookup
	EstimatedInputTokens int
	RequiredCapabilities []Capability
	RequestShape         *RequestShapeSummary
	Seed                 string
	// ManageClientLease tells Execute to acquire and defer-release ClientKey concurrency
	// via InflightProvider.TryAcquireClient. Leave false if ingress already acquired it.
	ManageClientLease bool
}

// RawExecRequest carries everything needed to execute a multimodal HTTP relay
// (embeddings, rerank, images_generations, images_edits, audio_speech,
// audio_transcriptions, audio_translations) or a Realtime WebSocket proxy session.
type RawExecRequest struct {
	RequestID            string
	ClientKey            *ClientKey
	ClientAgent          string
	Group                *RouteGroup
	InboundProtocol      Protocol
	RequestedModel       string
	Operation            string
	ContentType          string
	RawBody              []byte
	Headers              http.Header
	Query                url.Values
	Candidates           []Candidate
	EstimatedInputTokens int
	Seed                 string
	ManageClientLease    bool
}

// ExecResult summarizes execution outcome, token usage, cost, traces, and attempt history.
type ExecResult struct {
	ClientAgent      string
	Operation        string
	RejectStage      string
	GroupID          string
	RoutingStrategy  RoutingStrategy
	InboundProtocol  Protocol
	UpstreamProtocol Protocol
	IsPassthrough    bool
	RequestedModel   string
	UpstreamModel    string
	UpstreamID       string
	UpstreamKeyID    string
	StatusCode       int
	ErrorClass       ErrorClass
	ErrorMessage     string
	Attempts         int
	Hedged           bool
	HedgeWon         bool
	CacheAffinityHit bool
	TTFTMs           int64
	TotalMs          int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	EstimatedCostUSD float64
	ResponseID       string
	RequestShape     *RequestShapeSummary
	ScoreTrace       []CandidateScoreTrace
	AttemptTrail     []AttemptRecord
	Committed        bool
	Err              error
}

// ToRequestLog converts ExecResult into a RequestLog ready for persistence.
func (r ExecResult) ToRequestLog(id, clientKeyID string, createdAt time.Time) RequestLog {
	return RequestLog{
		ID:               id,
		CreatedAt:        createdAt,
		ClientKeyID:      clientKeyID,
		ClientAgent:      r.ClientAgent,
		Operation:        r.Operation,
		RejectStage:      r.RejectStage,
		GroupID:          r.GroupID,
		RoutingStrategy:  r.RoutingStrategy,
		InboundProtocol:  r.InboundProtocol,
		UpstreamProtocol: r.UpstreamProtocol,
		IsPassthrough:    r.IsPassthrough,
		RequestedModel:   r.RequestedModel,
		UpstreamModel:    r.UpstreamModel,
		UpstreamID:       r.UpstreamID,
		UpstreamKeyID:    r.UpstreamKeyID,
		StatusCode:       r.StatusCode,
		ErrorClass:       r.ErrorClass,
		ErrorMessage:     r.ErrorMessage,
		Attempts:         r.Attempts,
		Hedged:           r.Hedged,
		HedgeWon:         r.HedgeWon,
		CacheAffinityHit: r.CacheAffinityHit,
		TTFTMs:           r.TTFTMs,
		TotalMs:          r.TotalMs,
		InputTokens:      r.InputTokens,
		OutputTokens:     r.OutputTokens,
		CacheReadTokens:  r.CacheReadTokens,
		CacheWriteTokens: r.CacheWriteTokens,
		EstimatedCostUSD: r.EstimatedCostUSD,
		RequestShape:     r.RequestShape,
		ScoreTrace:       r.ScoreTrace,
		AttemptTrail:     r.AttemptTrail,
	}
}
