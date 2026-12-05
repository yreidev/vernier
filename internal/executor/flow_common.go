package executor

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"
)

type flowSummaryConfig struct {
	FallbackPrefix   string
	CanceledSummary  string
	CompletedSummary func(res *domain.ExecResult, elapsedMs int64) string
}

type flowTracker struct {
	flow    domain.FlowObserver
	start   time.Time
	cfg     flowSummaryConfig
	mu      sync.Mutex
	curFlow domain.LiveRouteFlow
}

func newFlowTracker(
	flow domain.FlowObserver,
	requestID, clientAgent, operation, requestedModel string,
	inbound domain.Protocol,
	clientKey *domain.ClientKey,
	group *domain.RouteGroup,
	start time.Time,
	cfg flowSummaryConfig,
) *flowTracker {
	if flow == nil {
		return nil
	}
	flowID := strings.TrimSpace(requestID)
	if flowID == "" {
		prefix := cfg.FallbackPrefix
		if prefix == "" {
			prefix = "req"
		}
		flowID = fmt.Sprintf("%s-%d", prefix, start.UnixNano())
	}
	cur := domain.LiveRouteFlow{
		RequestID:       flowID,
		ClientAgent:     clientAgent,
		InboundProtocol: inbound,
		Operation:       operation,
		RequestedModel:  requestedModel,
		State:           "in_flight",
		StartedAt:       start,
		UpdatedAt:       start,
	}
	if clientKey != nil {
		cur.ClientKeyID = clientKey.ID
		cur.ClientKeyName = clientKey.Name
	}
	if group != nil {
		cur.GroupID = group.ID
		cur.GroupName = group.Name
	}
	flow.OnRequestStart(cur)
	return &flowTracker{
		flow:    flow,
		start:   start,
		cfg:     cfg,
		curFlow: cur,
	}
}

func (t *flowTracker) Update(fn func(*domain.LiveRouteFlow)) {
	if t == nil || t.flow == nil {
		return
	}
	t.mu.Lock()
	fn(&t.curFlow)
	now := time.Now()
	t.curFlow.UpdatedAt = now
	t.curFlow.ElapsedMs = now.Sub(t.start).Milliseconds()
	snap := t.curFlow
	t.mu.Unlock()
	t.flow.OnRequestUpdate(snap)
}

func (t *flowTracker) Finish(res *domain.ExecResult) {
	if t == nil || t.flow == nil || res == nil {
		return
	}
	t.mu.Lock()
	finalFlow := t.curFlow
	t.mu.Unlock()

	now := time.Now()
	elapsedMs := now.Sub(t.start).Milliseconds()
	finalFlow.UpdatedAt = now
	finalFlow.ElapsedMs = elapsedMs
	finalFlow.StatusCode = res.StatusCode
	finalFlow.TTFTMs = res.TTFTMs
	finalFlow.StickyHit = res.CacheAffinityHit
	if res.GroupID != "" {
		finalFlow.GroupID = res.GroupID
	}
	if res.UpstreamID != "" {
		finalFlow.UpstreamID = res.UpstreamID
	}
	if res.UpstreamKeyID != "" {
		finalFlow.KeyID = res.UpstreamKeyID
	}
	if res.UpstreamModel != "" {
		finalFlow.UpstreamModel = res.UpstreamModel
	}
	if res.Attempts > 1 {
		finalFlow.Switched = true
	}

	switch {
	case res.StatusCode == 499 || res.ErrorClass == domain.ErrClassClientCanceled:
		finalFlow.State = "canceled"
		if t.cfg.CanceledSummary != "" {
			finalFlow.StatusSummary = t.cfg.CanceledSummary
		} else {
			finalFlow.StatusSummary = "499 · 客户端已取消"
		}
	case res.StatusCode >= 200 && res.StatusCode < 400 && res.ErrorClass == "":
		finalFlow.State = "completed"
		if t.cfg.CompletedSummary != nil {
			finalFlow.StatusSummary = t.cfg.CompletedSummary(res, elapsedMs)
		} else {
			finalFlow.StatusSummary = fmt.Sprintf("%d · %dms", res.StatusCode, elapsedMs)
		}
	default:
		finalFlow.State = "error"
		if res.ErrorClass != "" {
			finalFlow.StatusSummary = fmt.Sprintf("%d · %s", res.StatusCode, res.ErrorClass)
		} else {
			finalFlow.StatusSummary = fmt.Sprintf("%d · 执行失败", res.StatusCode)
		}
	}
	t.flow.OnRequestFinish(finalFlow)
}

func (e *Engine) acquireClientLease(
	w http.ResponseWriter,
	reqStart time.Time,
	manageLease bool,
	clientKey *domain.ClientKey,
	inbound domain.Protocol,
	res *domain.ExecResult,
) (func(), bool) {
	if !manageLease || clientKey == nil || clientKey.MaxConcurrency <= 0 || e.inflight == nil {
		return nil, true
	}
	ok, release := e.inflight.TryAcquireClient(clientKey.ID, clientKey.MaxConcurrency)
	if ok {
		return release, true
	}
	res.StatusCode = http.StatusTooManyRequests
	res.ErrorClass = domain.ErrClassRateLimit
	res.ErrorMessage = "client key max concurrency exceeded"
	res.RejectStage = "client_concurrency"
	res.TotalMs = time.Since(reqStart).Milliseconds()
	protocol.WriteError(w, inbound, http.StatusTooManyRequests, "rate_limit_error", res.ErrorMessage)
	res.Committed = true
	res.Err = errors.New(res.ErrorMessage)
	return nil, false
}

func (e *Engine) reconcileUpstreamTokens(keyID string, reserved bool, reservedTokens int, inTok, outTok int64) {
	if e.rateLimiter == nil || !reserved || keyID == "" {
		return
	}
	actualTokens := int(inTok + outTok)
	if actualTokens <= 0 {
		return
	}
	if delta := actualTokens - reservedTokens; delta != 0 {
		e.rateLimiter.ReconcileTokens("upstream_key", keyID, delta)
	}
}

func candidateProtocol(cand domain.Candidate) domain.Protocol {
	if cand.Upstream != nil {
		return cand.Upstream.Protocol
	}
	return ""
}

func candidateCostUSD(cand domain.Candidate, u protocol.UsageInfo) float64 {
	return domain.EstimateCostUSD(candidateProtocol(cand), cand.Price, cand.CostMultiplier, u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens)
}

func backfillFailedRouteTarget(res *domain.ExecResult) {
	if res == nil || len(res.AttemptTrail) == 0 {
		return
	}
	last := res.AttemptTrail[len(res.AttemptTrail)-1]
	if res.UpstreamID == "" {
		res.UpstreamID = last.UpstreamID
	}
	if res.UpstreamKeyID == "" {
		res.UpstreamKeyID = last.KeyID
	}
	if res.UpstreamModel == "" {
		res.UpstreamModel = last.UpstreamModel
	}
	if res.GroupID == "" {
		res.GroupID = last.GroupID
	}
	if res.UpstreamProtocol == "" && res.UpstreamID != "" {
		for _, tr := range res.ScoreTrace {
			if tr.UpstreamID == res.UpstreamID && tr.UpstreamProtocol != "" {
				res.UpstreamProtocol = tr.UpstreamProtocol
				res.IsPassthrough = tr.UpstreamProtocol == res.InboundProtocol
				break
			}
		}
	}
}
