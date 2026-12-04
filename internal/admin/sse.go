package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

const (
	DefaultSSEInterval = 2 * time.Second
	ActiveSSEInterval  = 1 * time.Second
)

// HandleSSE serves GET /api/admin/events, pushing both default OverviewResponse messages
// and named `topology` RoutingTopologyResponse events (1s cadence while traffic is in flight,
// 2s when idle).
func (s *Server) HandleSSE(w http.ResponseWriter, r *http.Request) {
	if s.shutdownCh != nil {
		select {
		case <-s.shutdownCh:
			return
		default:
		}
	}

	windowMinutes := 60
	if raw := r.URL.Query().Get("windowMinutes"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			windowMinutes = parsed
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)

	idleInterval := s.sseInterval
	if idleInterval <= 0 {
		idleInterval = DefaultSSEInterval
	}
	activeInterval := ActiveSSEInterval
	if idleInterval < activeInterval {
		activeInterval = idleInterval
	}

	push := func() (hasInflight bool, ok bool) {
		overview, err := s.buildOverview(r.Context(), windowMinutes)
		if err != nil {
			return false, false
		}
		payload, err := json.Marshal(overview)
		if err != nil {
			return false, false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			return false, false
		}

		topo := s.buildRoutingTopology()
		topoPayload, err := json.Marshal(topo)
		if err == nil {
			if _, err := fmt.Fprintf(w, "event: topology\ndata: %s\n\n", topoPayload); err != nil {
				return false, false
			}
		}

		if flusher != nil {
			flusher.Flush()
		}
		return overview.ActiveInflight > 0 || topo.TotalInflight > 0, true
	}

	busy, ok := push()
	if !ok {
		return
	}

	nextDelay := func(active bool) time.Duration {
		if active {
			return activeInterval
		}
		return idleInterval
	}

	timer := time.NewTimer(nextDelay(busy))
	defer timer.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case <-timer.C:
			busy, ok = push()
			if !ok {
				return
			}
			timer.Reset(nextDelay(busy))
		}
	}
}
