package health

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	DefaultProbeInterval    = 2 * time.Minute
	defaultProbeTimeout     = 15 * time.Second
	defaultProbeConcurrency = 4
)

// LookupKeyFunc resolves an UpstreamKey ID to its parent Upstream and UpstreamKey.
// Matches domain.RoutingProvider.FindUpstreamKey directly.
type LookupKeyFunc func(keyID string) (*domain.Upstream, *domain.UpstreamKey, bool)

// ProbeFunc executes a lightweight real request against (upstream, key, model).
type ProbeFunc func(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) (ok bool, latencyMs float64, err error)

// Prober periodically probes cooled-down and outlier-ejected keys to accelerate self-healing.
type Prober struct {
	tracker     *Tracker
	lookup      LookupKeyFunc
	probeFn     ProbeFunc
	interval    time.Duration
	timeout     time.Duration
	concurrency int
	nowFn       func() time.Time
}

// NewProber creates a background self-healing prober.
// If interval <= 0, DefaultProbeInterval (2m) is used.
func NewProber(tracker *Tracker, lookup LookupKeyFunc, probeFn ProbeFunc, interval time.Duration) *Prober {
	if interval <= 0 {
		interval = DefaultProbeInterval
	}
	return &Prober{
		tracker:     tracker,
		lookup:      lookup,
		probeFn:     probeFn,
		interval:    interval,
		timeout:     defaultProbeTimeout,
		concurrency: defaultProbeConcurrency,
		nowFn:       time.Now,
	}
}

// Start runs the periodic probe loop until ctx is canceled.
func (p *Prober) Start(ctx context.Context) {
	if p == nil || p.tracker == nil || p.lookup == nil || p.probeFn == nil {
		return
	}
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.RunOnce(ctx)
		}
	}
}

// RunOnce executes a single scan of all cooled-down/outlier-ejected keys.
func (p *Prober) RunOnce(ctx context.Context) {
	if p == nil || p.tracker == nil || p.lookup == nil || p.probeFn == nil {
		return
	}

	now := p.nowFn()
	keyIDs := p.tracker.KeysNeedingProbe(now)
	if len(keyIDs) == 0 {
		return
	}

	sem := make(chan struct{}, p.concurrency)
	var wg sync.WaitGroup

	for _, keyID := range keyIDs {
		if ctx.Err() != nil {
			break
		}
		upstream, key, found := p.lookup(keyID)
		if !found || upstream == nil || key == nil || !upstream.Enabled || !key.Enabled {
			continue
		}
		model := chooseProbeModel(upstream, key)

		sem <- struct{}{}
		wg.Add(1)
		go func(kid string, up *domain.Upstream, k *domain.UpstreamKey, m string) {
			defer wg.Done()
			defer func() { <-sem }()

			probeCtx, cancel := context.WithTimeout(ctx, p.timeout)
			defer cancel()

			ok, latencyMs, _ := p.probeFn(probeCtx, up, k, m)
			if ok {
				p.tracker.RecordProbeResult(kid, m, true, latencyMs, p.nowFn())
			}
		}(keyID, upstream, key, model)
	}

	wg.Wait()
}

func chooseProbeModel(up *domain.Upstream, key *domain.UpstreamKey) string {
	if up == nil {
		return ""
	}
	if up.ProbeModel != "" {
		return up.ProbeModel
	}
	pickFrom := func(models []string) string {
		for _, kw := range []string{"gpt-4o-mini", "gpt-4.1-mini", "gpt-5-mini", "haiku", "flash", "mini"} {
			for _, m := range models {
				lower := strings.ToLower(m)
				if m != "" && !strings.Contains(m, "*") && strings.Contains(lower, kw) && !strings.Contains(lower, "embedding") {
					return m
				}
			}
		}
		for _, m := range models {
			lower := strings.ToLower(m)
			if m != "" && !strings.Contains(m, "*") && lower != "auto" && !strings.Contains(lower, "embedding") {
				return m
			}
		}
		return ""
	}
	if key != nil && len(key.ModelAllowlist) > 0 {
		if m := pickFrom(key.ModelAllowlist); m != "" {
			return m
		}
	}
	if m := pickFrom(up.SupportedModels); m != "" {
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
