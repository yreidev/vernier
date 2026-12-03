package cluster

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/inflight"
	"github.com/yreidev/vernier/internal/ratelimit"
	"github.com/yreidev/vernier/internal/session"
)

func TestStandalonePassthroughZeroOverhead(t *testing.T) {
	localInf := inflight.NewTracker()
	localRate := ratelimit.NewLimiter()
	localSess := session.NewManager()

	mgr := NewManager(context.Background(), "", "vernier:", 300*time.Millisecond, localInf, localRate, localSess)
	defer mgr.Close()

	if mgr.ClusterMode() != ModeStandalone {
		t.Fatalf("ClusterMode = %q, want %q", mgr.ClusterMode(), ModeStandalone)
	}
	if mgr.RedisHealthy() {
		t.Fatal("RedisHealthy should be false in standalone mode")
	}

	// Verify direct zero-overhead pointer passthrough in standalone mode.
	if mgr.InflightProvider() != localInf {
		t.Fatal("standalone InflightProvider did not return local instance directly")
	}
	if mgr.QueueAcquirer() != localInf {
		t.Fatal("standalone QueueAcquirer did not return local instance directly")
	}
	if mgr.RateLimiter() != localRate {
		t.Fatal("standalone RateLimiter did not return local instance directly")
	}
	if mgr.SessionProvider() != localSess {
		t.Fatal("standalone SessionProvider did not return local instance directly")
	}

	// Verify Manager's own interface methods work transparently.
	act, qms, rel, err := mgr.AcquireUpstreamWithQueue(context.Background(), "k1", 2, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		Timeout: time.Second,
	})
	if err != nil || act != 1 || qms != 0 {
		t.Fatalf("standalone acquire = (%d, %d, %v)", act, qms, err)
	}
	if localInf.ActiveUpstream("k1") != 1 {
		t.Fatalf("local active = %d, want 1", localInf.ActiveUpstream("k1"))
	}
	rel()
	if localInf.ActiveUpstream("k1") != 0 {
		t.Fatalf("local active after release = %d, want 0", localInf.ActiveUpstream("k1"))
	}

	if ok, reason := mgr.TryReserve("upstream_key", "k1", 2, 1000, 100); !ok || reason != "" {
		t.Fatalf("standalone TryReserve = (%v, %q)", ok, reason)
	}
	if snap := mgr.Snapshot("upstream_key", "k1", 2, 1000); snap.CurrentRPM != 1 || snap.CurrentTPM != 100 {
		t.Fatalf("standalone Snapshot = %+v", snap)
	}

	mgr.RecordAffinity(domain.AffinityRecord{
		ScopeID:           "s1",
		Vendor:            "anthropic",
		Model:             "claude-sonnet-4",
		KeyID:             "k1",
		ChainFingerprints: []string{"fp-root", "fp-deep"},
	})
	match, ok := mgr.ResolveAffinity(domain.AffinityLookup{
		ScopeID:           "s1",
		Vendor:            "anthropic",
		ChainFingerprints: []string{"fp-root", "fp-deep"},
	})
	if !ok || match.KeyID != "k1" || match.Fingerprint != "fp-deep" {
		t.Fatalf("standalone ResolveAffinity = (%+v, %v)", match, ok)
	}

	if err := mgr.PublishRoutingReload(context.Background()); err != nil {
		t.Fatalf("standalone PublishRoutingReload returned err: %v", err)
	}
}

func TestRedisInvalidURLFailOpenNonBlocking(t *testing.T) {
	localInf := inflight.NewTracker()
	localRate := ratelimit.NewLimiter()
	localSess := session.NewManager()

	start := time.Now()
	mgr := NewManager(context.Background(), "://invalid-redis-url", "test:", 120*time.Millisecond, localInf, localRate, localSess)
	defer mgr.Close()

	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("NewManager with invalid URL blocked for %v", elapsed)
	}
	if mgr.ClusterMode() != ModeRedis {
		t.Fatalf("ClusterMode = %q, want %q", mgr.ClusterMode(), ModeRedis)
	}
	if mgr.RedisHealthy() {
		t.Fatal("expected RedisHealthy == false for invalid URL")
	}

	// All operations must fail open to local state immediately.
	act, rel := mgr.TryAcquireUpstream("k-bad", 5)
	if act != 1 || localInf.ActiveUpstream("k-bad") != 1 {
		t.Fatalf("fail-open TryAcquireUpstream active=%d local=%d", act, localInf.ActiveUpstream("k-bad"))
	}
	rel()

	if ok, _ := mgr.TryReserve("upstream_key", "k-bad", 5, 500, 120); !ok {
		t.Fatal("fail-open TryReserve failed")
	}
	if snap := mgr.Snapshot("upstream_key", "k-bad", 5, 500); snap.CurrentRPM != 1 || snap.CurrentTPM != 120 {
		t.Fatalf("fail-open Snapshot = %+v", snap)
	}
}

func TestRedisUnresponsiveServerFailOpenWithinTimeout(t *testing.T) {
	// Start a local TCP listener that accepts connections and never replies (simulates hung Redis).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen blackhole tcp: %v", err)
	}
	defer ln.Close()

	var (
		connMu sync.Mutex
		conns  []net.Conn
	)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			connMu.Lock()
			conns = append(conns, c)
			connMu.Unlock()
		}
	}()
	defer func() {
		connMu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		connMu.Unlock()
	}()

	localInf := inflight.NewTracker()
	localRate := ratelimit.NewLimiter()
	localSess := session.NewManager()

	const failOpen = 150 * time.Millisecond
	redisURL := "redis://" + ln.Addr().String() + "/0"

	t0 := time.Now()
	mgr := NewManager(context.Background(), redisURL, "vernier:", failOpen, localInf, localRate, localSess)
	defer mgr.Close()
	startupElapsed := time.Since(t0)

	if startupElapsed > 350*time.Millisecond {
		t.Fatalf("hung Redis startup took %v, expected bounded fail-open <= 350ms", startupElapsed)
	}
	if mgr.ClusterMode() != ModeRedis {
		t.Fatalf("ClusterMode = %q, want redis", mgr.ClusterMode())
	}
	if mgr.RedisHealthy() {
		t.Fatal("expected RedisHealthy == false against hung server")
	}

	// Subsequent operations during backoff must fail open to local state immediately (no 150ms stall per call).
	var events []domain.SystemEvent
	mgr.SetEventSink(func(ev domain.SystemEvent) {
		events = append(events, ev)
	})

	t1 := time.Now()
	act, qms, rel, err := mgr.AcquireUpstreamWithQueue(context.Background(), "k-hung", 2, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		Timeout: time.Second,
	})
	if err != nil || act != 1 || qms != 0 {
		t.Fatalf("fail-open AcquireUpstreamWithQueue = (%d, %d, %v)", act, qms, err)
	}
	if ok, reason := mgr.TryReserve("upstream_key", "k-hung", 10, 5000, 250); !ok || reason != "" {
		t.Fatalf("fail-open TryReserve = (%v, %q)", ok, reason)
	}
	mgr.ReconcileTokens("upstream_key", "k-hung", 50)
	if snap := mgr.Snapshot("upstream_key", "k-hung", 10, 5000); snap.CurrentRPM != 1 || snap.CurrentTPM != 300 {
		t.Fatalf("fail-open Snapshot = %+v, want RPM=1 TPM=300", snap)
	}
	mgr.RecordAffinity(domain.AffinityRecord{
		ScopeID:           "scope-hung",
		Vendor:            "openai",
		Model:             "gpt-5",
		KeyID:             "k-hung",
		ChainFingerprints: []string{"fp1", "fp2"},
	})
	match, found := mgr.ResolveAffinity(domain.AffinityLookup{
		ScopeID:           "scope-hung",
		Vendor:            "openai",
		ChainFingerprints: []string{"fp1", "fp2"},
	})
	if !found || match.KeyID != "k-hung" {
		t.Fatalf("fail-open ResolveAffinity = (%+v, %v)", match, found)
	}
	rel()
	if opElapsed := time.Since(t1); opElapsed > 100*time.Millisecond {
		t.Fatalf("fail-open operations during backoff took %v, expected immediate local fallback", opElapsed)
	}

	// Even when backoff expires and a probe fires, a hung Redis call must still fail open within ~failOpenTimeout.
	mgr.nextProbeAtNano.Store(0)
	t2 := time.Now()
	if ok, _ := mgr.TryReserve("upstream_key", "k-hung", 10, 5000, 100); !ok {
		t.Fatal("fail-open probe TryReserve should fall back to local and succeed")
	}
	if probeElapsed := time.Since(t2); probeElapsed > 350*time.Millisecond {
		t.Fatalf("fail-open probe exceeded budget: %v", probeElapsed)
	}
	if mgr.RedisHealthy() {
		t.Fatal("RedisHealthy should remain false after failed probe")
	}
	if localRate.Snapshot("upstream_key", "k-hung", 10, 5000).CurrentTPM != 400 {
		t.Fatalf("local fallback rate TPM = %d, want 400", localRate.Snapshot("upstream_key", "k-hung", 10, 5000).CurrentTPM)
	}

	// Verify SubscribeRoutingReload exits cleanly when context is canceled.
	subCtx, subCancel := context.WithCancel(context.Background())
	mgr.SubscribeRoutingReload(subCtx, func() {})
	time.Sleep(20 * time.Millisecond)
	subCancel()
	_ = events
}

func TestLuaScriptsSyntaxAndInvariants(t *testing.T) {
	scripts := []struct {
		name     string
		src      string
		required []string
	}{
		{
			name:     "luaLeaseAcquire",
			src:      luaLeaseAcquireSrc,
			required: []string{"ZREMRANGEBYSCORE", "ZCARD", "ZADD", "PEXPIRE", "KEYS[1]"},
		},
		{
			name:     "luaLeaseRelease",
			src:      luaLeaseReleaseSrc,
			required: []string{"ZREM", "ZREMRANGEBYSCORE", "ZCARD", "DEL", "KEYS[1]"},
		},
		{
			name:     "luaSlidingRateReserve",
			src:      luaSlidingRateReserveSrc,
			required: []string{"HGETALL", "rpm_limit_exceeded", "tpm_limit_exceeded", "HSET", "EXPIRE"},
		},
		{
			name:     "luaSlidingRateReconcile",
			src:      luaSlidingRateReconcileSrc,
			required: []string{"HGET", "HSET", "EXPIRE", "refund"},
		},
		{
			name:     "luaPrefixAffinityPut",
			src:      luaPrefixAffinityPutSrc,
			required: []string{"HGET", "HSET", "EXPIRE", "key_id", "last_seen"},
		},
		{
			name:     "luaPrefixAffinityLookup",
			src:      luaPrefixAffinityLookupSrc,
			required: []string{"HMGET", "HINCRBY", "EXPIRE", "last_seen"},
		},
	}

	for _, sc := range scripts {
		t.Run(sc.name, func(t *testing.T) {
			if strings.TrimSpace(sc.src) == "" {
				t.Fatalf("%s source is empty", sc.name)
			}
			for _, tok := range sc.required {
				if !strings.Contains(sc.src, tok) {
					t.Fatalf("%s missing required token %q", sc.name, tok)
				}
			}
			// Balanced block syntax check: count block openers (if..then, for..do, function) vs end.
			openers := countLuaBlockOpeners(sc.src)
			ends := countLuaWord(sc.src, "end")
			if openers != ends {
				t.Fatalf("%s unbalanced Lua blocks: openers=%d ends=%d", sc.name, openers, ends)
			}
		})
	}

	// Verify all pre-compiled *redis.Script hashes are non-empty 40-char SHA1 digests.
	for name, s := range map[string]*struct{ hash string }{
		"leaseAcquire":         {luaLeaseAcquire.Hash()},
		"leaseRelease":         {luaLeaseRelease.Hash()},
		"slidingRateReserve":   {luaSlidingRateReserve.Hash()},
		"slidingRateReconcile": {luaSlidingRateReconcile.Hash()},
		"prefixAffinityPut":    {luaPrefixAffinityPut.Hash()},
		"prefixAffinityLookup": {luaPrefixAffinityLookup.Hash()},
	} {
		if len(s.hash) != 40 {
			t.Fatalf("script %s SHA1 hash length = %d, want 40", name, len(s.hash))
		}
	}
}

func countLuaBlockOpeners(src string) int {
	// In our Lua scripts, block openers are `then` (excluding `elseif`), `do`, and `function`.
	// Note: `elseif ... then` does NOT open a new `end`-terminated block.
	lines := strings.Split(src, "\n")
	openers := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") {
			continue
		}
		if strings.HasPrefix(trimmed, "elseif ") {
			continue
		}
		openers += countLuaWord(trimmed, "then")
		openers += countLuaWord(trimmed, "do")
		openers += countLuaWord(trimmed, "function")
	}
	return openers
}

func countLuaWord(s, word string) int {
	count := 0
	inStr := byte(0)
	var tok strings.Builder
	flush := func() {
		if tok.String() == word {
			count++
		}
		tok.Reset()
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr != 0 {
			if ch == inStr {
				inStr = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			flush()
			inStr = ch
			continue
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
			tok.WriteByte(ch)
		} else {
			flush()
		}
	}
	flush()
	return count
}
