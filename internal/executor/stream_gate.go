package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tmaxmax/go-sse"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"
)

const (
	// PrebufferEvents caps how many non-keepalive, non-content SSE events ContentGate
	// buffers before requiring a valid content frame (INV-GATE-01). Reasoning streams
	// on OpenAI Responses routinely emit 8-20+ lifecycle/item envelope events before
	// the first text delta, so 128 prevents false-positive truncation while still
	// bounding runaway empty-frame loops alongside FirstContentTimeout and MaxBufferBytes.
	PrebufferEvents = 128

	// MaxBufferBytes caps both single SSE event size in go-sse and total prebuffer size (10 MiB).
	MaxBufferBytes = 10 << 20

	// DefaultKeepaliveInterval is the post-commit idle keepalive interval (INV-GATE-04).
	DefaultKeepaliveInterval = 5 * time.Second
)

const (
	GateVerdictValid               = "valid"
	GateVerdictEmptyStream         = "empty_stream"
	GateVerdictEmbeddedError       = "embedded_error"
	GateVerdictFirstContentTimeout = "first_content_timeout"
	GateVerdictDecodeError         = "decode_error"
	GateVerdictBufferOverflow      = "buffer_overflow"
	GateVerdictNonStreamInvalid    = "non_stream_invalid"
)

// GateConfig customizes ContentGate buffering and keepalive thresholds.
type GateConfig struct {
	PrebufferEvents   int
	MaxBufferBytes    int
	KeepaliveInterval time.Duration
}

func (c GateConfig) normalized() GateConfig {
	if c.PrebufferEvents <= 0 {
		c.PrebufferEvents = PrebufferEvents
	}
	if c.MaxBufferBytes <= 0 {
		c.MaxBufferBytes = MaxBufferBytes
	}
	if c.KeepaliveInterval <= 0 {
		c.KeepaliveInterval = DefaultKeepaliveInterval
	}
	return c
}

// ContentGate enforces INV-GATE-01..04 pre-commit validation for both streaming SSE
// and non-streaming JSON upstream responses.
type ContentGate struct {
	cfg GateConfig
}

// NewContentGate constructs a ContentGate with defaults for any zero fields in cfg.
func NewContentGate(cfg GateConfig) *ContentGate {
	return &ContentGate{cfg: cfg.normalized()}
}

type sseReadItem struct {
	ev  sse.Event
	err error
}

// GatedStream represents a validated streaming upstream response whose headers and
// prebuffered events have passed ContentGate (VerdictValid) and are ready to commit
// atomically to an http.ResponseWriter.
type GatedStream struct {
	UpstreamProtocol domain.Protocol
	Prebuffer        []sse.Event
	Headers          http.Header
	TTFT             time.Duration
	keepalive        time.Duration

	body      io.ReadCloser
	evCh      <-chan sseReadItem
	stopCh    chan struct{}
	closeOnce sync.Once
	onClose   func()
}

// Close closes the upstream body, stops the SSE reader goroutine, and runs cleanup hooks.
func (s *GatedStream) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		if s.stopCh != nil {
			close(s.stopCh)
		}
		if s.body != nil {
			_ = s.body.Close()
		}
		if s.onClose != nil {
			s.onClose()
		}
	})
}

// GatedNonStream represents a validated non-streaming JSON response ready to commit.
type GatedNonStream struct {
	UpstreamProtocol domain.Protocol
	Body             []byte
	Headers          http.Header
	TTFT             time.Duration
}

// OpenStream consumes an upstream HTTP 200 SSE body into the prebuffer until either:
//   - a valid content frame is observed (returns GatedStream, nil), OR
//   - empty EOF, embedded error, firstContentTimeout, buffer overflow, or decode failure occurs
//     (closes body and returns a retryable ClassifiedError with ErrClassFake200EmptyStream).
//
// Zero bytes are written to the downstream client during OpenStream (INV-GATE-01, INV-GATE-03).
func (g *ContentGate) OpenStream(
	ctx context.Context,
	upstreamProto domain.Protocol,
	body io.ReadCloser,
	headers http.Header,
	firstContentTimeout time.Duration,
	startTime time.Time,
) (*GatedStream, *ClassifiedError) {
	if body == nil {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictEmptyStream,
			Message:     "empty upstream response body",
		}
	}

	evCh := make(chan sseReadItem, 1)
	stopCh := make(chan struct{})
	maxEventSize := g.cfg.MaxBufferBytes

	go func() {
		defer close(evCh)
		for ev, err := range sse.Read(body, &sse.ReadConfig{MaxEventSize: maxEventSize}) {
			item := sseReadItem{ev: ev, err: err}
			select {
			case evCh <- item:
			case <-stopCh:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	gs := &GatedStream{
		UpstreamProtocol: upstreamProto,
		Headers:          headers,
		keepalive:        g.cfg.KeepaliveInterval,
		body:             body,
		evCh:             evCh,
		stopCh:           stopCh,
	}

	var timer *time.Timer
	var timerCh <-chan time.Time
	if firstContentTimeout > 0 {
		timer = time.NewTimer(firstContentTimeout)
		timerCh = timer.C
		defer timer.Stop()
	}

	prebuf := make([]sse.Event, 0, min(g.cfg.PrebufferEvents, 16))
	nonContentEvents := 0
	bufBytes := 0

	for {
		select {
		case <-ctx.Done():
			gs.Close()
			return nil, &ClassifiedError{
				Class:       domain.ErrClassServerOrTransport,
				StatusCode:  http.StatusGatewayTimeout,
				Retryable:   !errors.Is(ctx.Err(), context.Canceled),
				GateVerdict: GateVerdictFirstContentTimeout,
				Message:     ctx.Err().Error(),
				Cause:       ctx.Err(),
			}

		case <-timerCh:
			gs.Close()
			return nil, &ClassifiedError{
				Class:       domain.ErrClassFake200EmptyStream,
				StatusCode:  http.StatusGatewayTimeout,
				Retryable:   true,
				GateVerdict: GateVerdictFirstContentTimeout,
				Message:     fmt.Sprintf("first content timeout exceeded (%s)", firstContentTimeout),
			}

		case item, ok := <-evCh:
			if !ok {
				// Stream reached EOF before producing any valid content frame.
				gs.Close()
				return nil, &ClassifiedError{
					Class:       domain.ErrClassFake200EmptyStream,
					StatusCode:  http.StatusOK,
					Retryable:   true,
					GateVerdict: GateVerdictEmptyStream,
					Message:     "upstream returned HTTP 200 with empty stream before valid content",
				}
			}

			if item.err != nil {
				gs.Close()
				return nil, &ClassifiedError{
					Class:       domain.ErrClassFake200EmptyStream,
					StatusCode:  http.StatusOK,
					Retryable:   true,
					GateVerdict: GateVerdictDecodeError,
					Message:     fmt.Sprintf("SSE decode error before commit: %v", item.err),
					Cause:       item.err,
				}
			}

			ev := item.ev
			if errMsg, isErr := detectEmbeddedStreamError(ev); isErr {
				gs.Close()
				return nil, &ClassifiedError{
					Class:       domain.ErrClassFake200EmptyStream,
					StatusCode:  http.StatusOK,
					Retryable:   true,
					GateVerdict: GateVerdictEmbeddedError,
					Message:     errMsg,
				}
			}

			evSize := len(ev.Type) + len(ev.Data) + len(ev.LastEventID) + 16
			bufBytes += evSize
			if bufBytes > g.cfg.MaxBufferBytes {
				gs.Close()
				return nil, &ClassifiedError{
					Class:       domain.ErrClassFake200EmptyStream,
					StatusCode:  http.StatusOK,
					Retryable:   true,
					GateVerdict: GateVerdictBufferOverflow,
					Message:     fmt.Sprintf("prebuffer exceeded %d bytes before valid content", g.cfg.MaxBufferBytes),
				}
			}

			prebuf = append(prebuf, ev)

			if IsValidStreamEvent(upstreamProto, ev) {
				gs.Prebuffer = prebuf
				gs.TTFT = time.Since(startTime)
				return gs, nil
			}

			// If the upstream sent [DONE] before any valid content, treat as empty stream immediately.
			if strings.TrimSpace(ev.Data) == "[DONE]" {
				gs.Close()
				return nil, &ClassifiedError{
					Class:       domain.ErrClassFake200EmptyStream,
					StatusCode:  http.StatusOK,
					Retryable:   true,
					GateVerdict: GateVerdictEmptyStream,
					Message:     "upstream closed stream with [DONE] without emitting valid content",
				}
			}

			if !isKeepaliveSSEEvent(ev) {
				nonContentEvents++
			}
			if nonContentEvents >= g.cfg.PrebufferEvents {
				gs.Close()
				return nil, &ClassifiedError{
					Class:       domain.ErrClassFake200EmptyStream,
					StatusCode:  http.StatusOK,
					Retryable:   true,
					GateVerdict: GateVerdictBufferOverflow,
					Message:     fmt.Sprintf("exceeded %d prebuffer events without valid content", g.cfg.PrebufferEvents),
				}
			}
		}
	}
}

// CommitAndRelay commits HTTP 200 SSE headers once, flushes all prebuffered events,
// relays the remainder of the stream with protocol-native keepalive every KeepaliveInterval
// (INV-GATE-04), and returns aggregated UsageInfo and any post-commit error.
func (s *GatedStream) CommitAndRelay(
	ctx context.Context,
	w http.ResponseWriter,
	inboundProto domain.Protocol,
	bridge *protocol.Bridge,
	model string,
	originalReq, translatedReq []byte,
) (protocol.UsageInfo, error) {
	defer s.Close()

	var usage protocol.UsageInfo
	flusher, _ := w.(http.Flusher)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	isPassthrough := s.UpstreamProtocol == inboundProto
	var transParam any
	sawDone := false
	wroteChatDone := false
	terminalDelivered := false

	writeEvent := func(ev sse.Event) error {
		dataBytes := []byte(ev.Data)
		usage.Merge(protocol.ExtractUsage(s.UpstreamProtocol, dataBytes))
		isTerm := isTerminalStreamEvent(s.UpstreamProtocol, ev)
		if strings.TrimSpace(ev.Data) == "[DONE]" {
			sawDone = true
		}

		if isPassthrough {
			frame := formatRawSSEEvent(ev)
			if len(frame) == 0 {
				return nil
			}
			if _, err := w.Write(frame); err != nil {
				return err
			}
			if flusher != nil {
				flusher.Flush()
			}
			if isTerm {
				terminalDelivered = true
			}
			return nil
		}

		if bridge == nil {
			return fmt.Errorf("protocol bridge required for cross-protocol stream %s -> %s", s.UpstreamProtocol, inboundProto)
		}
		chunks, err := bridge.TranslateStreamChunk(ctx, s.UpstreamProtocol, inboundProto, model, originalReq, translatedReq, dataBytes, &transParam)
		if err != nil {
			return err
		}
		for _, ch := range chunks {
			usage.Merge(protocol.ExtractUsage(inboundProto, ch))
			wire := protocol.FormatSSEChunk(ch)
			if len(wire) == 0 {
				continue
			}
			if _, err := w.Write(wire); err != nil {
				return err
			}
		}
		if isTerm && inboundProto == domain.ProtocolOpenAIChat && !wroteChatDone {
			if !sawDone {
				sawDone = true
				doneChunks, dErr := bridge.TranslateStreamChunk(ctx, s.UpstreamProtocol, inboundProto, model, originalReq, translatedReq, []byte("[DONE]"), &transParam)
				if dErr == nil {
					for _, ch := range doneChunks {
						usage.Merge(protocol.ExtractUsage(inboundProto, ch))
						if wire := protocol.FormatSSEChunk(ch); len(wire) > 0 {
							if _, err := w.Write(wire); err != nil {
								return err
							}
						}
					}
				}
			}
			if _, err := w.Write([]byte("data: [DONE]\n\n")); err != nil {
				return err
			}
			wroteChatDone = true
		}
		if flusher != nil {
			flusher.Flush()
		}
		if isTerm {
			terminalDelivered = true
		}
		return nil
	}

	// 1. Flush all prebuffered events.
	for _, ev := range s.Prebuffer {
		if err := writeEvent(ev); err != nil {
			return usage, err
		}
	}

	// 2. Relay live stream with idle native keepalive timer (INV-GATE-04).
	interval := s.keepalive
	if interval <= 0 {
		interval = DefaultKeepaliveInterval
	}
	keepaliveTimer := time.NewTimer(interval)
	defer keepaliveTimer.Stop()

	resetKeepalive := func() {
		if !keepaliveTimer.Stop() {
			select {
			case <-keepaliveTimer.C:
			default:
			}
		}
		keepaliveTimer.Reset(interval)
	}

	for {
		select {
		case <-ctx.Done():
			if terminalDelivered {
				return usage, nil
			}
			return usage, ctx.Err()

		case <-keepaliveTimer.C:
			ka := NativeKeepaliveFrame(inboundProto)
			if _, err := w.Write(ka); err != nil {
				return usage, err
			}
			if flusher != nil {
				flusher.Flush()
			}
			keepaliveTimer.Reset(interval)

		case item, ok := <-s.evCh:
			if !ok {
				// Stream finished cleanly. Flush cross-protocol terminal markers if needed.
				if !isPassthrough && bridge != nil {
					if !sawDone {
						doneChunks, err := bridge.TranslateStreamChunk(ctx, s.UpstreamProtocol, inboundProto, model, originalReq, translatedReq, []byte("[DONE]"), &transParam)
						if err == nil {
							for _, ch := range doneChunks {
								usage.Merge(protocol.ExtractUsage(inboundProto, ch))
								if wire := protocol.FormatSSEChunk(ch); len(wire) > 0 {
									if _, wErr := w.Write(wire); wErr != nil && !terminalDelivered {
										return usage, wErr
									}
								}
							}
						}
					}
					if inboundProto == domain.ProtocolOpenAIChat && !wroteChatDone {
						if _, wErr := w.Write([]byte("data: [DONE]\n\n")); wErr != nil && !terminalDelivered {
							return usage, wErr
						}
						wroteChatDone = true
					}
					if flusher != nil {
						flusher.Flush()
					}
				}
				return usage, nil
			}
			if item.err != nil {
				if terminalDelivered && (errors.Is(item.err, context.Canceled) || ctx.Err() != nil) {
					return usage, nil
				}
				return usage, item.err
			}
			resetKeepalive()
			if err := writeEvent(item.ev); err != nil {
				if terminalDelivered && (errors.Is(err, context.Canceled) || ctx.Err() != nil) {
					return usage, nil
				}
				return usage, err
			}
		}
	}
}

// ValidateNonStream reads and validates a non-streaming HTTP 200 JSON body before commit
// (INV-GATE-01, INV-GATE-02, INV-GATE-03).
func (g *ContentGate) ValidateNonStream(
	ctx context.Context,
	upstreamProto domain.Protocol,
	body io.ReadCloser,
	headers http.Header,
	operation string,
	timeout time.Duration,
	startTime time.Time,
) (*GatedNonStream, *ClassifiedError) {
	if body == nil {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictNonStreamInvalid,
			Message:     "empty non-stream response body",
		}
	}
	defer body.Close()

	type readResult struct {
		data []byte
		err  error
	}
	resCh := make(chan readResult, 1)
	maxBytes := int64(g.cfg.MaxBufferBytes)

	go func() {
		raw, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
		resCh <- readResult{data: raw, err: err}
	}()

	var timer *time.Timer
	var timerCh <-chan time.Time
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		timerCh = timer.C
		defer timer.Stop()
	}

	var raw []byte
	select {
	case <-ctx.Done():
		_ = body.Close()
		return nil, &ClassifiedError{
			Class:       domain.ErrClassServerOrTransport,
			StatusCode:  http.StatusGatewayTimeout,
			Retryable:   !errors.Is(ctx.Err(), context.Canceled),
			GateVerdict: GateVerdictFirstContentTimeout,
			Message:     ctx.Err().Error(),
			Cause:       ctx.Err(),
		}
	case <-timerCh:
		_ = body.Close()
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusGatewayTimeout,
			Retryable:   true,
			GateVerdict: GateVerdictFirstContentTimeout,
			Message:     fmt.Sprintf("non-stream response timeout exceeded (%s)", timeout),
		}
	case res := <-resCh:
		if res.err != nil {
			return nil, &ClassifiedError{
				Class:       domain.ErrClassFake200EmptyStream,
				StatusCode:  http.StatusOK,
				Retryable:   true,
				GateVerdict: GateVerdictDecodeError,
				Message:     fmt.Sprintf("failed reading non-stream response: %v", res.err),
				Cause:       res.err,
			}
		}
		raw = res.data
	}

	if int64(len(raw)) > maxBytes {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictBufferOverflow,
			Message:     fmt.Sprintf("non-stream response exceeded %d bytes", maxBytes),
		}
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !gjson.ValidBytes(trimmed) {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictNonStreamInvalid,
			Message:     "upstream returned empty or malformed JSON on HTTP 200",
		}
	}

	root := gjson.ParseBytes(trimmed)
	if errField := root.Get("error"); errField.Exists() && errField.Type != gjson.Null {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictEmbeddedError,
			Message:     extractErrorMessage(trimmed),
			Body:        trimmed,
		}
	}
	if root.Get("type").String() == "error" {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictEmbeddedError,
			Message:     extractErrorMessage(trimmed),
			Body:        trimmed,
		}
	}

	if !IsValidNonStreamJSON(upstreamProto, operation, root) {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictNonStreamInvalid,
			Message:     "upstream HTTP 200 JSON lacks valid content fields",
		}
	}

	return &GatedNonStream{
		UpstreamProtocol: upstreamProto,
		Body:             trimmed,
		Headers:          headers,
		TTFT:             time.Since(startTime),
	}, nil
}

// NativeKeepaliveFrame returns the protocol-native SSE keepalive frame (INV-GATE-04).
func NativeKeepaliveFrame(proto domain.Protocol) []byte {
	if proto == domain.ProtocolAnthropic {
		return []byte("event: ping\ndata: {\"type\":\"ping\"}\n\n")
	}
	return []byte(": ping\n\n")
}

// isTerminalStreamEvent reports whether ev marks the clean protocol-level completion
// of an upstream SSE stream ([DONE], response.completed/incomplete, or message_stop).
func isTerminalStreamEvent(proto domain.Protocol, ev sse.Event) bool {
	data := strings.TrimSpace(ev.Data)
	if data == "[DONE]" {
		return true
	}
	if data == "" {
		return false
	}
	evType := strings.TrimSpace(ev.Type)
	if evType == "" && gjson.Valid(data) {
		evType = gjson.Get(data, "type").String()
	}
	switch proto {
	case domain.ProtocolOpenAIResponses:
		return evType == "response.completed" || evType == "response.incomplete"
	case domain.ProtocolAnthropic:
		return evType == "message_stop"
	default:
		return false
	}
}

// IsValidStreamEvent implements INV-GATE-02 valid content frame detection for all 4 protocols.
func IsValidStreamEvent(proto domain.Protocol, ev sse.Event) bool {
	data := strings.TrimSpace(ev.Data)
	if data == "" || data == "[DONE]" || !gjson.Valid(data) {
		return false
	}
	root := gjson.Parse(data)

	switch proto {
	case domain.ProtocolAnthropic:
		evType := strings.TrimSpace(ev.Type)
		if evType == "" {
			evType = root.Get("type").String()
		}
		switch evType {
		case "content_block_delta":
			delta := root.Get("delta")
			if delta.Get("text").String() != "" ||
				delta.Get("thinking").String() != "" ||
				delta.Get("partial_json").String() != "" {
				return true
			}
		case "content_block_start":
			cb := root.Get("content_block")
			cbType := cb.Get("type").String()
			if cbType == "tool_use" || cbType == "server_tool_use" {
				return true
			}
			if cb.Get("text").String() != "" || cb.Get("thinking").String() != "" {
				return true
			}
		}
		return false

	case domain.ProtocolOpenAIChat:
		choices := root.Get("choices")
		if !choices.IsArray() {
			return false
		}
		valid := false
		choices.ForEach(func(_, ch gjson.Result) bool {
			delta := ch.Get("delta")
			if delta.Get("content").String() != "" ||
				delta.Get("reasoning_content").String() != "" ||
				delta.Get("reasoning").String() != "" {
				valid = true
				return false
			}
			if tc := delta.Get("tool_calls"); tc.IsArray() && len(tc.Array()) > 0 {
				valid = true
				return false
			}
			if fc := delta.Get("function_call"); fc.Exists() && fc.Type == gjson.JSON && fc.Raw != "{}" {
				valid = true
				return false
			}
			return true
		})
		return valid

	case domain.ProtocolOpenAIResponses:
		evType := strings.TrimSpace(ev.Type)
		if evType == "" {
			evType = root.Get("type").String()
		}
		switch evType {
		case "response.output_text.delta",
			"response.refusal.delta",
			"response.function_call_arguments.delta",
			"response.custom_tool_call_input.delta",
			"response.mcp_call_arguments.delta",
			"response.reasoning_summary_text.delta",
			"response.reasoning_text.delta",
			"response.code_interpreter_call_code.delta",
			"response.audio.delta",
			"response.audio_transcript.delta":
			return root.Get("delta").String() != ""
		case "response.output_item.added":
			return isResponsesActionItemType(root.Get("item.type").String())
		case "response.output_item.done":
			item := root.Get("item")
			if isResponsesActionItemType(item.Get("type").String()) {
				return true
			}
			if item.Get("encrypted_content").String() != "" {
				return true
			}
			if c := item.Get("content"); c.IsArray() && len(c.Array()) > 0 {
				return true
			}
			if s := item.Get("summary"); s.IsArray() && len(s.Array()) > 0 {
				return true
			}
			return false
		case "response.completed", "response.incomplete":
			if root.Get("response.output_text").String() != "" {
				return true
			}
			out := root.Get("response.output")
			return out.IsArray() && len(out.Array()) > 0
		}
		return false

	case domain.ProtocolGemini:
		cands := root.Get("candidates")
		if !cands.IsArray() {
			return false
		}
		valid := false
		cands.ForEach(func(_, cand gjson.Result) bool {
			parts := cand.Get("content.parts")
			if !parts.IsArray() || len(parts.Array()) == 0 {
				return true
			}
			parts.ForEach(func(_, part gjson.Result) bool {
				if part.Get("text").String() != "" ||
					part.Get("thought").String() != "" ||
					part.Get("functionCall").Exists() ||
					part.Get("inlineData").Exists() ||
					part.Get("executableCode").Exists() {
					valid = true
					return false
				}
				return true
			})
			return !valid
		})
		return valid

	default:
		return false
	}
}

// IsValidNonStreamJSON checks that a parsed HTTP 200 JSON payload contains valid content fields.
func IsValidNonStreamJSON(proto domain.Protocol, operation string, root gjson.Result) bool {
	if operation == "count_tokens" {
		return root.Get("input_tokens").Exists() || root.Get("totalTokens").Exists()
	}

	switch proto {
	case domain.ProtocolAnthropic:
		content := root.Get("content")
		return content.IsArray() && len(content.Array()) > 0

	case domain.ProtocolOpenAIChat:
		choices := root.Get("choices")
		if !choices.IsArray() || len(choices.Array()) == 0 {
			return false
		}
		valid := false
		choices.ForEach(func(_, ch gjson.Result) bool {
			msg := ch.Get("message")
			if msg.Get("content").String() != "" ||
				msg.Get("reasoning_content").String() != "" ||
				msg.Get("reasoning").String() != "" ||
				ch.Get("text").String() != "" {
				valid = true
				return false
			}
			if tc := msg.Get("tool_calls"); tc.IsArray() && len(tc.Array()) > 0 {
				valid = true
				return false
			}
			if fc := msg.Get("function_call"); fc.Exists() && fc.Type == gjson.JSON && fc.Raw != "{}" {
				valid = true
				return false
			}
			return true
		})
		return valid

	case domain.ProtocolOpenAIResponses:
		if root.Get("status").String() == "failed" {
			return false
		}
		if root.Get("output_text").String() != "" {
			return true
		}
		out := root.Get("output")
		return out.IsArray() && len(out.Array()) > 0

	case domain.ProtocolGemini:
		cands := root.Get("candidates")
		if !cands.IsArray() || len(cands.Array()) == 0 {
			return false
		}
		valid := false
		cands.ForEach(func(_, cand gjson.Result) bool {
			parts := cand.Get("content.parts")
			if parts.IsArray() && len(parts.Array()) > 0 {
				valid = true
				return false
			}
			return true
		})
		return valid

	default:
		return root.IsObject()
	}
}

func isResponsesActionItemType(itemType string) bool {
	switch itemType {
	case "function_call",
		"custom_tool_call",
		"local_shell_call",
		"shell_call",
		"apply_patch_call",
		"web_search_call",
		"file_search_call",
		"mcp_call",
		"computer_call",
		"code_interpreter_call",
		"image_generation_call":
		return true
	default:
		return false
	}
}

func isKeepaliveSSEEvent(ev sse.Event) bool {
	t := strings.ToLower(strings.TrimSpace(ev.Type))
	if t == "ping" || t == "keepalive" || t == "heartbeat" {
		return true
	}
	data := strings.TrimSpace(ev.Data)
	if data == "" {
		return t == ""
	}
	if gjson.Valid(data) {
		jt := strings.ToLower(gjson.Get(data, "type").String())
		if jt == "ping" || jt == "keepalive" || jt == "heartbeat" {
			return true
		}
	}
	return false
}

func detectEmbeddedStreamError(ev sse.Event) (string, bool) {
	if strings.EqualFold(strings.TrimSpace(ev.Type), "error") {
		msg := extractErrorMessage([]byte(ev.Data))
		if msg == "" {
			msg = "embedded SSE error event"
		}
		return msg, true
	}

	data := strings.TrimSpace(ev.Data)
	if data == "" || data == "[DONE]" || !gjson.Valid(data) {
		return "", false
	}
	root := gjson.Parse(data)
	if errField := root.Get("error"); errField.Exists() && errField.Type != gjson.Null {
		msg := extractErrorMessage([]byte(data))
		if msg == "" {
			msg = "embedded JSON error payload in SSE stream"
		}
		return msg, true
	}
	typ := root.Get("type").String()
	if typ == "error" || typ == "response.failed" {
		msg := extractErrorMessage([]byte(data))
		if msg == "" {
			msg = "upstream stream event type=" + typ
		}
		return msg, true
	}
	return "", false
}

func formatRawSSEEvent(ev sse.Event) []byte {
	var buf bytes.Buffer
	if ev.Type != "" {
		buf.WriteString("event: ")
		buf.WriteString(ev.Type)
		buf.WriteByte('\n')
	}
	if ev.LastEventID != "" {
		buf.WriteString("id: ")
		buf.WriteString(ev.LastEventID)
		buf.WriteByte('\n')
	}
	if ev.Data != "" {
		for _, line := range strings.Split(ev.Data, "\n") {
			buf.WriteString("data: ")
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	if buf.Len() == 0 {
		return nil
	}
	buf.WriteByte('\n')
	return buf.Bytes()
}

// CollectResponsesStreamAsNonStream executes a non-streaming gate check against an
// openai_responses upstream that received stream=true (required by Codex/stream-only
// upstreams). If the upstream responds with JSON rather than SSE, it delegates to
// ValidateNonStream. Otherwise it reads SSE events, guards first-content latency with
// firstContentTimeout, collects the terminal response.completed / response.incomplete
// payload, and returns it as a validated GatedNonStream.
func (g *ContentGate) CollectResponsesStreamAsNonStream(
	ctx context.Context,
	upstreamProto domain.Protocol,
	body io.ReadCloser,
	headers http.Header,
	operation string,
	firstContentTimeout time.Duration,
	startTime time.Time,
) (*GatedNonStream, *ClassifiedError) {
	ct := strings.ToLower(strings.TrimSpace(headers.Get("Content-Type")))
	if strings.Contains(ct, "application/json") || (ct != "" && !strings.Contains(ct, "event-stream")) {
		return g.ValidateNonStream(ctx, upstreamProto, body, headers, operation, firstContentTimeout, startTime)
	}
	if body == nil {
		return nil, &ClassifiedError{
			Class:       domain.ErrClassFake200EmptyStream,
			StatusCode:  http.StatusOK,
			Retryable:   true,
			GateVerdict: GateVerdictEmptyStream,
			Message:     "upstream returned empty response body",
		}
	}

	if firstContentTimeout <= 0 {
		firstContentTimeout = 15 * time.Second
	}

	stopCh := make(chan struct{})
	defer close(stopCh)
	defer body.Close()

	evCh := make(chan sse.Event)
	errCh := make(chan error, 1)

	go func() {
		defer close(evCh)
		for ev, err := range sse.Read(body, &sse.ReadConfig{MaxEventSize: g.cfg.MaxBufferBytes}) {
			if err != nil {
				select {
				case errCh <- err:
				default:
				}
				return
			}
			select {
			case evCh <- ev:
			case <-stopCh:
				return
			}
		}
		select {
		case errCh <- io.EOF:
		default:
		}
	}()

	timer := time.NewTimer(firstContentTimeout)
	defer timer.Stop()
	timerCh := timer.C

	var ttft time.Duration
	gotFirstContent := false
	prebufCount := 0
	prebufBytes := 0
	var finalResp []byte

	finishWithFinal := func() (*GatedNonStream, *ClassifiedError) {
		if len(finalResp) == 0 {
			verdict := GateVerdictEmptyStream
			msg := "upstream closed stream without emitting valid content"
			if gotFirstContent {
				verdict = GateVerdictNonStreamInvalid
				msg = "upstream stream ended before response.completed"
			}
			return nil, &ClassifiedError{
				Class:       domain.ErrClassFake200EmptyStream,
				StatusCode:  http.StatusOK,
				Retryable:   true,
				GateVerdict: verdict,
				Message:     msg,
			}
		}
		trimmed := bytes.TrimSpace(finalResp)
		if !gjson.ValidBytes(trimmed) || !IsValidNonStreamJSON(upstreamProto, operation, gjson.ParseBytes(trimmed)) {
			return nil, &ClassifiedError{
				Class:       domain.ErrClassFake200EmptyStream,
				StatusCode:  http.StatusOK,
				Retryable:   true,
				GateVerdict: GateVerdictNonStreamInvalid,
				Message:     "collected Responses payload failed structural gate validation",
			}
		}
		if ttft == 0 {
			ttft = time.Since(startTime)
		}
		return &GatedNonStream{
			UpstreamProtocol: upstreamProto,
			Body:             trimmed,
			Headers:          headers.Clone(),
			TTFT:             ttft,
		}, nil
	}

	for {
		select {
		case <-ctx.Done():
			return nil, &ClassifiedError{
				Class:     domain.ErrClassServerOrTransport,
				Retryable: true,
				Cause:     ctx.Err(),
				Message:   "context canceled while collecting non-stream SSE response",
			}

		case <-timerCh:
			return nil, &ClassifiedError{
				Class:       domain.ErrClassFake200EmptyStream,
				StatusCode:  http.StatusOK,
				Retryable:   true,
				GateVerdict: GateVerdictFirstContentTimeout,
				Message:     fmt.Sprintf("upstream did not emit valid content within %s", firstContentTimeout),
			}

		case err := <-errCh:
			if err == nil || errors.Is(err, io.EOF) {
				return finishWithFinal()
			}
			return nil, &ClassifiedError{
				Class:       domain.ErrClassFake200EmptyStream,
				StatusCode:  http.StatusOK,
				Retryable:   true,
				GateVerdict: GateVerdictDecodeError,
				Cause:       err,
				Message:     fmt.Sprintf("SSE read error during non-stream collection: %v", err),
			}

		case ev, ok := <-evCh:
			if !ok {
				// Drain errCh non-blockingly so real SSE decode errors aren't masked by closed evCh.
				select {
				case err := <-errCh:
					if err != nil && !errors.Is(err, io.EOF) {
						return nil, &ClassifiedError{
							Class:       domain.ErrClassFake200EmptyStream,
							StatusCode:  http.StatusOK,
							Retryable:   true,
							GateVerdict: GateVerdictDecodeError,
							Cause:       err,
							Message:     fmt.Sprintf("SSE read error during non-stream collection: %v", err),
						}
					}
				default:
				}
				return finishWithFinal()
			}

			if msg, isErr := detectEmbeddedStreamError(ev); isErr {
				return nil, &ClassifiedError{
					Class:       domain.ErrClassFake200EmptyStream,
					StatusCode:  http.StatusOK,
					Retryable:   true,
					GateVerdict: GateVerdictEmbeddedError,
					Message:     msg,
				}
			}

			data := strings.TrimSpace(ev.Data)
			if data == "[DONE]" {
				return finishWithFinal()
			}

			if !gotFirstContent {
				if IsValidStreamEvent(upstreamProto, ev) {
					gotFirstContent = true
					ttft = time.Since(startTime)
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timerCh = nil
				} else {
					prebufBytes += len(ev.Type) + len(ev.Data)
					if !isKeepaliveSSEEvent(ev) {
						prebufCount++
					}
					if prebufBytes > g.cfg.MaxBufferBytes {
						return nil, &ClassifiedError{
							Class:       domain.ErrClassFake200EmptyStream,
							StatusCode:  http.StatusOK,
							Retryable:   true,
							GateVerdict: GateVerdictBufferOverflow,
							Message:     fmt.Sprintf("prebuffer exceeded %d bytes before valid content", g.cfg.MaxBufferBytes),
						}
					}
					if prebufCount >= g.cfg.PrebufferEvents {
						return nil, &ClassifiedError{
							Class:       domain.ErrClassFake200EmptyStream,
							StatusCode:  http.StatusOK,
							Retryable:   true,
							GateVerdict: GateVerdictBufferOverflow,
							Message:     fmt.Sprintf("exceeded %d prebuffer events without valid content", g.cfg.PrebufferEvents),
						}
					}
				}
			}

			if data != "" && gjson.Valid(data) {
				root := gjson.Parse(data)
				typ := strings.TrimSpace(ev.Type)
				if typ == "" {
					typ = root.Get("type").String()
				}
				if typ == "response.completed" || typ == "response.incomplete" {
					if respField := root.Get("response"); respField.Exists() && respField.IsObject() {
						finalResp = []byte(respField.Raw)
					} else if root.Get("object").String() == "response" || root.Get("output").IsArray() {
						finalResp = []byte(data)
					}
					if len(finalResp) > 0 {
						return finishWithFinal()
					}
				}
			}
		}
	}
}
