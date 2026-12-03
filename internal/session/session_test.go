package session

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

func TestINV_AFFIN_01_ChainedLongestPrefixMatch(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	mgr := NewManager(WithClock(getNow))

	// Turn 1: Anthropic request with tools in order [B, A, A(dup)] and no session header.
	body1 := []byte(`{
		"model": "claude-sonnet-4-20250514",
		"system": [{"type": "text", "text": "You are a systems architect.", "cache_control": {"type": "ephemeral"}}],
		"tools": [
			{"name": "read_file", "description": "Read a file", "input_schema": {"type": "object", "properties": {"path": {"type": "string"}}}},
			{"name": "bash", "description": "Run shell", "input_schema": {"type": "object", "properties": {"cmd": {"type": "string"}}}},
			{"name": "bash", "description": "Run shell", "input_schema": {"type": "object", "properties": {"cmd": {"type": "string"}}}}
		],
		"messages": [
			{"role": "user", "content": "Explain probabilistic routing."}
		]
	}`)

	chain1, est1, ext1, comp1, prev1 := ExtractFingerprint(domain.ProtocolAnthropic, body1)
	if len(chain1) != 2 {
		t.Fatalf("turn 1 chain len = %d, want 2 (depth 0 + 1 message)", len(chain1))
	}
	if len(chain1[0]) != 32 || len(chain1[1]) != 32 {
		t.Fatalf("expected 32-char XXH3-128 hex hashes, got %v", chain1)
	}
	if est1 <= 0 || ext1 || comp1 || prev1 != "" {
		t.Fatalf("unexpected metadata: est=%d ext1=%v comp1=%v prev1=%q", est1, ext1, comp1, prev1)
	}

	// Record Turn 1 affinity on key-alpha.
	scope := "ck1:grp1:claude-sonnet-4"
	mgr.RecordAffinity(domain.AffinityRecord{
		ScopeID:           scope,
		Vendor:            "anthropic",
		Model:             "claude-sonnet-4",
		UpstreamID:        "up1",
		UpstreamName:      "Anthropic Direct",
		KeyID:             "key-alpha",
		KeyName:           "alpha",
		ChainFingerprints: chain1,
	})

	// Turn 2: Tools reordered [A, B], cache_control moved, assistant reply + new user turn appended.
	body2 := []byte(`{
		"model": "claude-sonnet-4-20250514",
		"system": [{"type": "text", "text": "You are a systems architect."}],
		"tools": [
			{"name": "bash", "description": "Run shell", "input_schema": {"properties": {"cmd": {"type": "string"}}, "type": "object"}},
			{"name": "read_file", "description": "Read a file", "input_schema": {"properties": {"path": {"type": "string"}}, "type": "object"}}
		],
		"messages": [
			{"role": "user", "content": "Explain probabilistic routing."},
			{"role": "assistant", "content": "It uses Bayesian posteriors and Best-Prob integration."},
			{"role": "user", "content": [{"type": "text", "text": "Now show the Digamma formula.", "cache_control": {"type": "ephemeral", "ttl": "1h"}}]}
		]
	}`)

	chain2, _, ext2, _, _ := ExtractFingerprint(domain.ProtocolAnthropic, body2)
	if len(chain2) != 4 {
		t.Fatalf("turn 2 chain len = %d, want 4", len(chain2))
	}
	if !ext2 {
		t.Fatalf("expected extended1h = true when cache_control.ttl is 1h")
	}
	if chain2[0] != chain1[0] {
		t.Fatalf("Depth 0 mismatch despite identical system & reordered/deduped tools: %s vs %s", chain2[0], chain1[0])
	}
	if chain2[1] != chain1[1] {
		t.Fatalf("Depth 1 mismatch on unchanged turn 1 message: %s vs %s", chain2[1], chain1[1])
	}

	mu.Lock()
	now = now.Add(30 * time.Second)
	mu.Unlock()
	match, ok := mgr.ResolveAffinity(domain.AffinityLookup{
		ScopeID:           scope,
		Vendor:            "anthropic",
		Model:             "claude-sonnet-4",
		ChainFingerprints: chain2,
		ExtendedCache1h:   ext2,
	})
	if !ok {
		t.Fatalf("expected longest-prefix match on turn 2 without any session header")
	}
	if match.KeyID != "key-alpha" {
		t.Fatalf("matched key = %q, want key-alpha", match.KeyID)
	}
	if match.Fingerprint != chain1[1] {
		t.Fatalf("expected deepest matching prefix %s (depth 1), got %s", chain1[1], match.Fingerprint)
	}
	if match.Kind != "prefix_affinity" {
		t.Fatalf("match kind = %q, want prefix_affinity", match.Kind)
	}

	// Verify sliding window cap at 64 entries when conversation has > 64 messages.
	var msgs []string
	for i := 0; i < 80; i++ {
		msgs = append(msgs, fmt.Sprintf(`{"role":"user","content":"turn %d"}`, i))
	}
	longBody := []byte(`{"messages":[{"role":"system","content":"sys"},` + strings.Join(msgs, ",") + `]}`)
	longChain, _, _, _, _ := ExtractFingerprint(domain.ProtocolOpenAIChat, longBody)
	if len(longChain) != MaxChainWindow {
		t.Fatalf("long chain len = %d, want cap %d", len(longChain), MaxChainWindow)
	}

	// Verify Gemini protocol extraction works end-to-end.
	gemBody := []byte(`{
		"systemInstruction": {"parts": [{"text": "Be concise."}]},
		"tools": [{"functionDeclarations": [{"name": "search", "description": "web", "parameters": {"type": "object"}}]}],
		"contents": [{"role": "user", "parts": [{"text": "Hello Gemini"}]}]
	}`)
	gemChain, gemTok, _, _, _ := ExtractFingerprint(domain.ProtocolGemini, gemBody)
	if len(gemChain) != 2 || gemTok <= 0 {
		t.Fatalf("gemini extraction failed: chain=%v tokens=%d", gemChain, gemTok)
	}

	// Verify compaction skips prefix affinity match.
	compMatch, compOK := mgr.ResolveAffinity(domain.AffinityLookup{
		ScopeID:           scope,
		Vendor:            "anthropic",
		ChainFingerprints: chain2,
		ContextCompacted:  true,
	})
	if compOK || compMatch.KeyID != "" {
		t.Fatalf("expected compacted context to skip prefix affinity, got %+v", compMatch)
	}
}

func TestINV_AFFIN_02_HyperionRetentionAndStickyDecision(t *testing.T) {
	// 1. Verify exact 13-bucket Anthropic 5m cliff values & 1h stretch.
	if got := Retention("anthropic", 270*time.Second, false); math.Abs(got-0.78) > 1e-9 {
		t.Fatalf("anthropic 270s = %v, want 0.78", got)
	}
	if got := Retention("anthropic", 330*time.Second, false); math.Abs(got-0.45) > 1e-9 {
		t.Fatalf("anthropic 330s = %v, want 0.45", got)
	}
	if got := Retention("anthropic", 420*time.Second, false); math.Abs(got-0.20) > 1e-9 {
		t.Fatalf("anthropic 420s = %v, want 0.20", got)
	}
	// Extended 1h stretch: at 30 minutes (1800s -> effective 150s), retention stays hot (0.94 >= 0.25).
	if got := Retention("anthropic", 30*time.Minute, true); math.Abs(got-0.94) > 1e-9 {
		t.Fatalf("anthropic 1h extended @ 30m = %v, want 0.94", got)
	}
	// OpenAI long tail: 4800s == 0.15.
	if got := Retention("openai", 4800*time.Second, false); math.Abs(got-0.15) > 1e-9 {
		t.Fatalf("openai 4800s = %v, want 0.15", got)
	}
	// Gemini bucket check.
	if got := Retention("gemini", 330*time.Second, false); math.Abs(got-0.55) > 1e-9 {
		t.Fatalf("gemini 330s = %v, want 0.55", got)
	}
	// Default analytical power law: (1 + (t/1200)^1.35)^-1.
	wantDefault := 1.0 / (1.0 + math.Pow(600.0/1200.0, 1.35))
	if got := Retention("custom-vendor", 600*time.Second, false); math.Abs(got-wantDefault) > 1e-12 {
		t.Fatalf("default 600s = %v, want %v", got, wantDefault)
	}

	// 2. Verify ShouldKeepSticky protection & decisive break-sticky rules.
	healthy := domain.HealthView{Score: 95, Tier: domain.TierHealthy, EffectiveLimit: 10}
	warm := domain.HealthView{Score: 72, Tier: domain.TierWarm, EffectiveLimit: 5}
	risky := domain.HealthView{Score: 45, Tier: domain.TierRisky, EffectiveLimit: 1}
	banned := domain.HealthView{Score: 10, Tier: domain.TierBanned, EffectiveLimit: 0, CooldownRemainingSec: 120}

	hotMatch := domain.AffinityMatch{
		KeyID:        "k1",
		Fingerprint:  "fp1",
		Kind:         "prefix_affinity",
		IdleSeconds:  120,
		EstRetention: 0.85,
	}

	// Hot large context (>12000 tokens, q>=0.25, healthy/warm, p_f<=0.36, not spilled) -> KEEP.
	if !ShouldKeepSticky(hotMatch, 15000, healthy, 0.05, false) {
		t.Fatalf("expected sticky kept for healthy hot >12k session")
	}
	if !ShouldKeepSticky(hotMatch, 12001, warm, 0.36, false) {
		t.Fatalf("expected sticky kept for warm key at exact boundary p_f=0.36")
	}

	// Small context (<=12000 tokens) -> allow exploration (do not hard-pin).
	if ShouldKeepSticky(hotMatch, 12000, healthy, 0.05, false) {
		t.Fatalf("expected sticky NOT forced at <=12000 tokens")
	}

	// Cold retention (<0.25) -> abandon sticky.
	coldMatch := hotMatch
	coldMatch.EstRetention = 0.24
	if ShouldKeepSticky(coldMatch, 20000, healthy, 0.05, false) {
		t.Fatalf("expected sticky abandoned when q < 0.25")
	}

	// Risky or banned tier -> immediately abandon sticky.
	if ShouldKeepSticky(hotMatch, 20000, risky, 0.05, false) {
		t.Fatalf("expected sticky abandoned on risky tier")
	}
	if ShouldKeepSticky(hotMatch, 20000, banned, 0.05, false) {
		t.Fatalf("expected sticky abandoned on banned tier")
	}

	// p_f > 0.36 -> immediately abandon sticky.
	if ShouldKeepSticky(hotMatch, 20000, healthy, 0.361, false) {
		t.Fatalf("expected sticky abandoned when p_f > 0.36")
	}

	// Spilled / full concurrency -> immediately abandon sticky.
	if ShouldKeepSticky(hotMatch, 20000, healthy, 0.05, true) {
		t.Fatalf("expected sticky abandoned when spilled")
	}

	// Cooldown / outlier / model blocked -> immediately abandon sticky.
	cooldownHealth := healthy
	cooldownHealth.CooldownRemainingSec = 10
	if ShouldKeepSticky(hotMatch, 20000, cooldownHealth, 0.05, false) {
		t.Fatalf("expected sticky abandoned during cooldown")
	}
	outlierHealth := healthy
	outlierHealth.OutlierEjected = true
	if ShouldKeepSticky(hotMatch, 20000, outlierHealth, 0.05, false) {
		t.Fatalf("expected sticky abandoned when outlier ejected")
	}
	blockedHealth := healthy
	blockedHealth.IsModelBlocked = true
	if ShouldKeepSticky(hotMatch, 20000, blockedHealth, 0.05, false) {
		t.Fatalf("expected sticky abandoned when model blocked")
	}
}

func TestINV_AFFIN_03_OpenAIResponsesStrongContinuationAndTTL(t *testing.T) {
	var (
		mu  sync.Mutex
		now = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	mgr := NewManager(WithClock(getNow))

	// Extract previous_response_id from OpenAI Responses payload.
	respBody := []byte(`{
		"model": "gpt-5",
		"previous_response_id": "resp_abc12345",
		"input": "Continue the previous analysis."
	}`)
	chain, _, _, _, prevRespID := ExtractFingerprint(domain.ProtocolOpenAIResponses, respBody)
	if prevRespID != "resp_abc12345" {
		t.Fatalf("prevRespID = %q, want resp_abc12345", prevRespID)
	}
	if len(chain) != 2 {
		t.Fatalf("responses chain len = %d, want 2", len(chain))
	}

	// Bind response owner (1h TTL).
	mgr.BindResponseOwner("resp_abc12345", "up-oa", "OpenAI", "key-oa-2", "oa-key-2", "gpt-5")

	// Direct lookup succeeds.
	owner, ok := mgr.LookupResponseOwner("resp_abc12345")
	if !ok || owner != "key-oa-2" {
		t.Fatalf("LookupResponseOwner = (%q, %v), want (key-oa-2, true)", owner, ok)
	}

	// ResolveAffinity prioritizes response_pin and keeps sticky even for tiny token count.
	advance(20 * time.Minute)
	match, ok := mgr.ResolveAffinity(domain.AffinityLookup{
		ScopeID:              "ck:grp:gpt-5",
		PreviousResponseID:   prevRespID,
		Vendor:               "openai",
		Model:                "gpt-5",
		ChainFingerprints:    chain,
		EstimatedInputTokens: 50, // small follow-up
	})
	if !ok || match.Kind != "response_pin" || match.KeyID != "key-oa-2" {
		t.Fatalf("expected response_pin to key-oa-2, got %+v (ok=%v)", match, ok)
	}
	healthy := domain.HealthView{Score: 100, Tier: domain.TierHealthy, EffectiveLimit: 10}
	if !mgr.ShouldKeepSticky(match, 50, healthy, 0.01, false) {
		t.Fatalf("expected response_pin to remain sticky even with small token count")
	}

	// ListActive reports active response pin.
	active := mgr.ListActive(getNow())
	if len(active) != 1 || active[0].Fingerprint != "resp_abc12345" || active[0].Kind != "response_pin" {
		t.Fatalf("ListActive = %+v, want single resp_abc12345 pin", active)
	}

	// Clear by fingerprint unbinds cleanly.
	mgr.Clear("", "resp_abc12345")
	if _, ok := mgr.LookupResponseOwner("resp_abc12345"); ok {
		t.Fatalf("expected resp_abc12345 to be cleared")
	}

	// Re-bind and verify 1-hour expiration.
	mgr.BindResponseOwner("resp_ttl_test", "up-oa", "OpenAI", "key-oa-2", "oa-key-2", "gpt-5")
	advance(59 * time.Minute)
	if _, ok := mgr.LookupResponseOwner("resp_ttl_test"); !ok {
		t.Fatalf("expected resp_ttl_test to still be valid at 59m")
	}
	advance(2 * time.Minute) // 61m > 1h
	if _, ok := mgr.LookupResponseOwner("resp_ttl_test"); ok {
		t.Fatalf("expected resp_ttl_test to expire after 1h")
	}
}

func TestManagerListActiveDeduplicationAndClear(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	mgr := NewManager(WithClock(func() time.Time { return now }))

	mgr.RecordAffinity(domain.AffinityRecord{
		ScopeID:           "s1",
		Vendor:            "anthropic",
		Model:             "claude-sonnet-4",
		UpstreamID:        "up1",
		UpstreamName:      "Up1",
		KeyID:             "k1",
		KeyName:           "K1",
		ChainFingerprints: []string{"fp0", "fp1", "fp2"},
	})
	mgr.RecordAffinity(domain.AffinityRecord{
		ScopeID:           "s2",
		Vendor:            "openai",
		Model:             "gpt-5",
		UpstreamID:        "up2",
		UpstreamName:      "Up2",
		KeyID:             "k2",
		KeyName:           "K2",
		ChainFingerprints: []string{"fpA", "fpB"},
	})

	active := mgr.ListActive(now)
	if len(active) != 2 {
		t.Fatalf("expected 2 deduplicated tip sessions, got %d: %+v", len(active), active)
	}

	// Clearing tip "fp2" must also clear ancestor prefixes "fp0"/"fp1" of that chain,
	// without affecting session s2 on k2.
	mgr.Clear("", "fp2")
	if _, ok := mgr.ResolveAffinity(domain.AffinityLookup{ScopeID: "s1", ChainFingerprints: []string{"fp0", "fp1"}}); ok {
		t.Fatalf("expected ancestor prefixes of cleared chain to be invalidated")
	}
	if m, ok := mgr.ResolveAffinity(domain.AffinityLookup{ScopeID: "s2", ChainFingerprints: []string{"fpA", "fpB"}}); !ok || m.KeyID != "k2" {
		t.Fatalf("unrelated session s2 must remain intact, got %+v (ok=%v)", m, ok)
	}
}
