package routing

import (
	"context"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/yreidev/vernier/internal/domain"
)

// SnapshotLoader loads routing entities needed to compile an immutable routing graph snapshot.
// *store.Store satisfies this interface directly.
type SnapshotLoader interface {
	ListRouteGroups(ctx context.Context) ([]domain.RouteGroup, error)
	ListUpstreams(ctx context.Context) ([]domain.Upstream, error)
	ListModelPrices(ctx context.Context) ([]domain.ModelPrice, error)
	ListClientKeys(ctx context.Context) ([]domain.ClientKey, error)
}

// errorRulesLoader is an optional extension of SnapshotLoader implemented by *store.Store.
// Using an optional type assertion keeps external SnapshotLoader mocks 100% compatible.
type errorRulesLoader interface {
	ListErrorRules(ctx context.Context) ([]domain.ErrorRule, error)
}

type keyRef struct {
	upstream *domain.Upstream
	key      *domain.UpstreamKey
}

type compiledPrice struct {
	patternLower string
	specificity  int
	price        domain.ModelPrice
}

// Snapshot is an immutable, pre-indexed view of the routing graph for lock-free hot-path lookups.
type Snapshot struct {
	Version  uint64
	LoadedAt time.Time

	groupsByID       map[string]*domain.RouteGroup
	groupsBySlug     map[string]*domain.RouteGroup
	defaultGroup     *domain.RouteGroup
	allGroups        []*domain.RouteGroup
	upstreamsByID    map[string]*domain.Upstream
	allUpstreams     []*domain.Upstream
	keysByID         map[string]keyRef
	clientKeysByHash map[string]*domain.ClientKey
	pricesExact      map[string]domain.ModelPrice
	pricesWildcard   []compiledPrice
	errorRules       []domain.ErrorRule
}

// Manager implements domain.RoutingProvider and domain.ExtendedRoutingProvider
// using atomic.Pointer[Snapshot] for zero-lock reads.
type Manager struct {
	loader  SnapshotLoader
	snap    atomic.Pointer[Snapshot]
	version atomic.Uint64
}

var (
	_ domain.RoutingProvider         = (*Manager)(nil)
	_ domain.ExtendedRoutingProvider = (*Manager)(nil)
)

// NewManager creates a Manager backed by loader with an empty initial snapshot.
// Call Reload(ctx) to load routing state from the store.
func NewManager(loader SnapshotLoader) *Manager {
	m := &Manager{loader: loader}
	m.snap.Store(CompileSnapshot(0, nil, nil, nil, nil))
	return m
}

// NewLoadedManager creates a Manager and immediately compiles the initial snapshot via Reload.
func NewLoadedManager(ctx context.Context, loader SnapshotLoader) (*Manager, error) {
	m := NewManager(loader)
	if err := m.Reload(ctx); err != nil {
		return nil, err
	}
	return m, nil
}

// Snapshot returns the currently active immutable Snapshot without locking.
func (m *Manager) Snapshot() *Snapshot {
	return m.snap.Load()
}

// SetSnapshot atomically swaps the active snapshot (primarily useful for deterministic unit tests).
func (m *Manager) SetSnapshot(s *Snapshot) {
	if s == nil {
		s = CompileSnapshot(m.version.Add(1), nil, nil, nil, nil)
	}
	m.snap.Store(s)
}

// Reload loads all routing tables from SnapshotLoader, compiles a fresh immutable Snapshot,
// and atomically swaps it into place.
func (m *Manager) Reload(ctx context.Context) error {
	groups, err := m.loader.ListRouteGroups(ctx)
	if err != nil {
		return err
	}
	upstreams, err := m.loader.ListUpstreams(ctx)
	if err != nil {
		return err
	}
	prices, err := m.loader.ListModelPrices(ctx)
	if err != nil {
		return err
	}
	clientKeys, err := m.loader.ListClientKeys(ctx)
	if err != nil {
		return err
	}
	var errorRules []domain.ErrorRule
	if erl, ok := m.loader.(errorRulesLoader); ok {
		errorRules, err = erl.ListErrorRules(ctx)
		if err != nil {
			return err
		}
	}

	ver := m.version.Add(1)
	next := CompileSnapshot(ver, groups, upstreams, prices, clientKeys, errorRules...)
	m.snap.Store(next)
	return nil
}

// CompileSnapshot builds an immutable pre-indexed Snapshot from slices of domain entities.
func CompileSnapshot(
	version uint64,
	groups []domain.RouteGroup,
	upstreams []domain.Upstream,
	prices []domain.ModelPrice,
	clientKeys []domain.ClientKey,
	errorRules ...domain.ErrorRule,
) *Snapshot {
	s := &Snapshot{
		Version:          version,
		LoadedAt:         time.Now().UTC(),
		groupsByID:       make(map[string]*domain.RouteGroup, len(groups)),
		groupsBySlug:     make(map[string]*domain.RouteGroup, len(groups)),
		allGroups:        make([]*domain.RouteGroup, 0, len(groups)),
		upstreamsByID:    make(map[string]*domain.Upstream, len(upstreams)),
		allUpstreams:     make([]*domain.Upstream, 0, len(upstreams)),
		keysByID:         make(map[string]keyRef),
		clientKeysByHash: make(map[string]*domain.ClientKey, len(clientKeys)),
		pricesExact:      make(map[string]domain.ModelPrice, len(prices)),
	}

	for i := range groups {
		g := cloneRouteGroup(groups[i])
		s.groupsByID[g.ID] = g
		s.groupsBySlug[g.Slug] = g
		s.allGroups = append(s.allGroups, g)
		if g.Slug == "default" {
			s.defaultGroup = g
		}
	}
	if s.defaultGroup == nil {
		for _, g := range s.allGroups {
			if g.Enabled {
				s.defaultGroup = g
				break
			}
		}
	}

	for i := range upstreams {
		u := cloneUpstream(upstreams[i])
		s.upstreamsByID[u.ID] = u
		s.allUpstreams = append(s.allUpstreams, u)
		for j := range u.Keys {
			k := &u.Keys[j]
			s.keysByID[k.ID] = keyRef{
				upstream: u,
				key:      k,
			}
		}
	}

	// Reconcile bidirectional group_keys links so both G.KeyBindings and K.GroupIDs stay consistent
	// whether loaded from SQLite/PostgreSQL or constructed partially in in-memory unit tests.
	for _, g := range s.allGroups {
		for _, kb := range g.KeyBindings {
			kid := strings.TrimSpace(kb.UpstreamKeyID)
			if kid == "" {
				continue
			}
			if ref, ok := s.keysByID[kid]; ok {
				if !containsString(ref.key.GroupIDs, g.ID) {
					ref.key.GroupIDs = append(ref.key.GroupIDs, g.ID)
					sort.Strings(ref.key.GroupIDs)
				}
			}
		}
	}
	for _, u := range s.allUpstreams {
		for j := range u.Keys {
			k := &u.Keys[j]
			for _, gid := range k.GroupIDs {
				trimmedGID := strings.TrimSpace(gid)
				if trimmedGID == "" {
					continue
				}
				g, ok := s.groupsByID[trimmedGID]
				if !ok {
					continue
				}
				if !hasKeyBinding(g.KeyBindings, k.ID) {
					g.KeyBindings = append(g.KeyBindings, domain.GroupKeyBinding{
						GroupID:       g.ID,
						UpstreamKeyID: k.ID,
					})
				}
			}
		}
	}

	for i := range clientKeys {
		ck := cloneClientKey(clientKeys[i])
		if ck.TokenHash != "" {
			s.clientKeysByHash[ck.TokenHash] = ck
		}
	}

	for _, p := range prices {
		pat := strings.TrimSpace(p.ModelPattern)
		if pat == "" {
			continue
		}
		lower := strings.ToLower(pat)
		if !hasWildcard(lower) {
			s.pricesExact[lower] = p
		} else {
			s.pricesWildcard = append(s.pricesWildcard, compiledPrice{
				patternLower: lower,
				specificity:  patternSpecificity(lower),
				price:        p,
			})
		}
	}

	sort.Slice(s.pricesWildcard, func(i, j int) bool {
		if s.pricesWildcard[i].specificity != s.pricesWildcard[j].specificity {
			return s.pricesWildcard[i].specificity > s.pricesWildcard[j].specificity
		}
		if len(s.pricesWildcard[i].patternLower) != len(s.pricesWildcard[j].patternLower) {
			return len(s.pricesWildcard[i].patternLower) > len(s.pricesWildcard[j].patternLower)
		}
		return s.pricesWildcard[i].patternLower < s.pricesWildcard[j].patternLower
	})

	if len(errorRules) > 0 {
		enabledRules := make([]domain.ErrorRule, 0, len(errorRules))
		for _, r := range errorRules {
			if !r.Enabled {
				continue
			}
			enabledRules = append(enabledRules, cloneErrorRule(r))
		}
		sort.Slice(enabledRules, func(i, j int) bool {
			if enabledRules[i].Priority != enabledRules[j].Priority {
				return enabledRules[i].Priority > enabledRules[j].Priority
			}
			if !enabledRules[i].UpdatedAt.Equal(enabledRules[j].UpdatedAt) {
				return enabledRules[i].UpdatedAt.After(enabledRules[j].UpdatedAt)
			}
			return enabledRules[i].ID < enabledRules[j].ID
		})
		s.errorRules = enabledRules
	}

	return s
}

func (m *Manager) FindGroup(idOrSlug string) (*domain.RouteGroup, bool) {
	snap := m.snap.Load()
	if snap == nil {
		return nil, false
	}
	return snap.findGroup(idOrSlug)
}

func (m *Manager) DefaultGroup() (*domain.RouteGroup, bool) {
	snap := m.snap.Load()
	if snap == nil || snap.defaultGroup == nil {
		return nil, false
	}
	return snap.defaultGroup, true
}

func (m *Manager) FindClientKeyByHash(hash string) (*domain.ClientKey, bool) {
	snap := m.snap.Load()
	if snap == nil {
		return nil, false
	}
	ck, ok := snap.clientKeysByHash[hash]
	return ck, ok
}

func (m *Manager) AllUpstreams() []*domain.Upstream {
	snap := m.snap.Load()
	if snap == nil {
		return []*domain.Upstream{}
	}
	out := make([]*domain.Upstream, len(snap.allUpstreams))
	copy(out, snap.allUpstreams)
	return out
}

func (m *Manager) AllGroups() []*domain.RouteGroup {
	snap := m.snap.Load()
	if snap == nil {
		return []*domain.RouteGroup{}
	}
	out := make([]*domain.RouteGroup, len(snap.allGroups))
	copy(out, snap.allGroups)
	return out
}

func (m *Manager) FindUpstreamKey(keyID string) (*domain.Upstream, *domain.UpstreamKey, bool) {
	snap := m.snap.Load()
	if snap == nil {
		return nil, nil, false
	}
	ref, ok := snap.keysByID[keyID]
	if !ok {
		return nil, nil, false
	}
	return ref.upstream, ref.key, true
}

func (m *Manager) MatchPrice(model string) domain.ModelPrice {
	snap := m.snap.Load()
	if snap == nil {
		return fallbackModelPrice(model)
	}
	if p, ok := snap.matchPrice(model); ok {
		return p
	}
	return fallbackModelPrice(model)
}

// ErrorRules returns a copy of all enabled custom error rules sorted by priority DESC.
func (m *Manager) ErrorRules() []domain.ErrorRule {
	snap := m.snap.Load()
	if snap == nil || len(snap.errorRules) == 0 {
		return []domain.ErrorRule{}
	}
	out := make([]domain.ErrorRule, len(snap.errorRules))
	for i, r := range snap.errorRules {
		out[i] = cloneErrorRule(r)
	}
	return out
}

// ResolveFallbackModels resolves ordered, deduplicated fallback target models for requestedModel
// using exact match first, then doublestar wildcard specificity matching, excluding requestedModel itself.
func (m *Manager) ResolveFallbackModels(group *domain.RouteGroup, requestedModel string) []string {
	if group == nil || len(group.ModelFallbacks) == 0 {
		return nil
	}
	req := strings.TrimSpace(requestedModel)
	if req == "" {
		return nil
	}
	rawTargets, ok := matchFallbackModelList(group.ModelFallbacks, req)
	if !ok || len(rawTargets) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(rawTargets))
	out := make([]string, 0, len(rawTargets))
	for _, raw := range rawTargets {
		target := strings.TrimSpace(raw)
		if target == "" || strings.EqualFold(target, req) {
			continue
		}
		lower := strings.ToLower(target)
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, target)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ResolveContextFallbackModel resolves a larger-context fallback model for requestedModel
// when a context-window overflow occurs, using exact then doublestar wildcard matching.
func (m *Manager) ResolveContextFallbackModel(group *domain.RouteGroup, requestedModel string) (string, bool) {
	if group == nil || len(group.ContextFallbacks) == 0 {
		return "", false
	}
	req := strings.TrimSpace(requestedModel)
	if req == "" {
		return "", false
	}
	target, ok := matchRewriteMap(group.ContextFallbacks, req)
	if !ok {
		return "", false
	}
	target = strings.TrimSpace(target)
	if target == "" || strings.EqualFold(target, req) {
		return "", false
	}
	return target, true
}

// ResolveFallbackGroupChain returns the cycle-safe ordered fallback group chain [primary, fb1, fb2, ...]
// containing only enabled route groups reachable via FallbackGroupIDs.
func (m *Manager) ResolveFallbackGroupChain(primary *domain.RouteGroup) []*domain.RouteGroup {
	snap := m.snap.Load()
	if snap == nil || primary == nil || !primary.Enabled {
		return nil
	}
	visited := make(map[string]struct{}, 1+len(primary.FallbackGroupIDs))
	chain := make([]*domain.RouteGroup, 0, 1+len(primary.FallbackGroupIDs))
	queue := []*domain.RouteGroup{primary}
	if primary.ID != "" {
		visited[primary.ID] = struct{}{}
	}
	chain = append(chain, primary)

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ref := range cur.FallbackGroupIDs {
			fb, ok := snap.findGroup(ref)
			if !ok || fb == nil || !fb.Enabled {
				continue
			}
			if _, seen := visited[fb.ID]; seen {
				continue
			}
			visited[fb.ID] = struct{}{}
			chain = append(chain, fb)
			queue = append(queue, fb)
		}
	}
	return chain
}

// CountEffectiveGroupKeys counts the number of enabled UpstreamKeys under enabled Upstreams
// that belong to groupID (or slug) according to key-level isolation and channel-binding rules.
func (m *Manager) CountEffectiveGroupKeys(groupID string) int {
	snap := m.snap.Load()
	if snap == nil {
		return 0
	}
	return snap.CountEffectiveGroupKeys(groupID)
}

// CountEffectiveGroupKeys counts the number of enabled UpstreamKeys under enabled Upstreams
// that belong to groupID (or slug) in this immutable Snapshot.
func (s *Snapshot) CountEffectiveGroupKeys(groupID string) int {
	if s == nil {
		return 0
	}
	g, ok := s.findGroup(groupID)
	if !ok || g == nil {
		return 0
	}
	explicitKeyBindings := buildExplicitKeyBindings(g)
	upstreamBindings := buildUpstreamBindings(g)
	seenKeys := make(map[string]struct{})
	count := 0

	for _, u := range s.allUpstreams {
		if u == nil || !u.Enabled {
			continue
		}
		_, hasUpBinding := upstreamBindings[u.ID]
		for i := range u.Keys {
			k := &u.Keys[i]
			if !k.Enabled {
				continue
			}
			if _, dup := seenKeys[k.ID]; dup {
				continue
			}
			if _, _, included := resolveKeyMembership(g.ID, k, explicitKeyBindings, hasUpBinding); included {
				seenKeys[k.ID] = struct{}{}
				count++
			}
		}
	}
	return count
}

// ResolveCandidates resolves all executable (Upstream, Key, UpstreamModel) candidates for a request:
//   - filters disabled groups, upstreams, and keys
//   - enforces group.ModelAllowlist on requestedModel (when non-empty)
//   - enforces group.AllowCrossProtocol when inbound != upstream.Protocol
//   - enforces key-level group isolation (explicitKeyBindings / K.GroupIDs vs untagged channel inheritance)
//   - applies model rewrites/aliases (Binding ModelRewrites > Upstream ModelAliases; exact > doublestar wildcard)
//   - enforces Upstream.SupportedModels and UpstreamKey.ModelAllowlist
//   - computes effective Priority/Weight (GroupKeyBinding > Key > GroupUpstreamBinding > Upstream default) and CostMultiplier (Upstream.CostMultiplier * Key.GroupMultiplier)
//   - sets IsPassthrough = (inbound == upstream.Protocol) and attaches MatchPrice
func (m *Manager) ResolveCandidates(group *domain.RouteGroup, requestedModel string, inbound domain.Protocol) []domain.Candidate {
	snap := m.snap.Load()
	if snap == nil || group == nil || !group.Enabled {
		return nil
	}
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" {
		return nil
	}
	if len(group.ModelAllowlist) > 0 && !MatchesModelAllowlist(group.ModelAllowlist, requestedModel) {
		return nil
	}

	explicitKeyBindings := buildExplicitKeyBindings(group)
	upstreamBindings := buildUpstreamBindings(group)

	orderedUpstreams := snap.orderedCandidateUpstreams(group)
	var passthrough []domain.Candidate
	var crossProto []domain.Candidate
	seenKeys := make(map[string]struct{})

	for _, u := range orderedUpstreams {
		if u == nil || !u.Enabled {
			continue
		}

		isPassthrough := inbound == u.Protocol
		if !isPassthrough && !group.AllowCrossProtocol {
			continue
		}

		upBinding, hasUpBinding := upstreamBindings[u.ID]
		var groupRewrites map[string]string
		if hasUpBinding {
			groupRewrites = upBinding.ModelRewrites
		}

		upstreamModel, rewritten := resolveModelRewrite(requestedModel, groupRewrites, u.ModelAliases)
		if len(u.SupportedModels) > 0 {
			supported := MatchesModelAllowlist(u.SupportedModels, upstreamModel) ||
				(rewritten && MatchesModelAllowlist(u.SupportedModels, requestedModel))
			if !supported {
				continue
			}
		}

		var (
			price        domain.ModelPrice
			priceMatched bool
		)

		for i := range u.Keys {
			k := &u.Keys[i]
			if !k.Enabled {
				continue
			}
			if _, dup := seenKeys[k.ID]; dup {
				continue
			}

			kb, hasKeyBinding, included := resolveKeyMembership(group.ID, k, explicitKeyBindings, hasUpBinding)
			if !included {
				continue
			}

			if len(k.ModelAllowlist) > 0 {
				allowed := MatchesModelAllowlist(k.ModelAllowlist, requestedModel) ||
					MatchesModelAllowlist(k.ModelAllowlist, upstreamModel)
				if !allowed {
					continue
				}
			}
			seenKeys[k.ID] = struct{}{}

			if !priceMatched {
				var matched bool
				price, matched = snap.matchPrice(upstreamModel)
				if !matched && upstreamModel != requestedModel {
					price, matched = snap.matchPrice(requestedModel)
				}
				if !matched {
					price = fallbackModelPrice(upstreamModel)
				}
				priceMatched = true
			}

			priority := u.DefaultPriority
			if hasUpBinding && upBinding.PriorityOverride != nil {
				priority = *upBinding.PriorityOverride
			}
			if k.PriorityOverride != nil {
				priority = *k.PriorityOverride
			}
			if hasKeyBinding && kb.PriorityOverride != nil {
				priority = *kb.PriorityOverride
			}

			weight := u.DefaultWeight
			if hasUpBinding && upBinding.WeightOverride != nil {
				weight = *upBinding.WeightOverride
			}
			if k.WeightOverride != nil {
				weight = *k.WeightOverride
			}
			if hasKeyBinding && kb.WeightOverride != nil {
				weight = *kb.WeightOverride
			}
			if weight <= 0 {
				weight = 1
			}

			costMult := domain.EffectiveKeyCostMultiplier(u, k)

			paramOverrides, paramDeletes, headerOverrides, headerDeletes := mergeCandidateOverrides(u, upBinding, hasUpBinding)

			cand := domain.Candidate{
				GroupID:         group.ID,
				Upstream:        u,
				Key:             k,
				UpstreamModel:   upstreamModel,
				IsPassthrough:   isPassthrough,
				Priority:        priority,
				Weight:          weight,
				CostMultiplier:  costMult,
				Price:           price,
				ParamOverrides:  paramOverrides,
				ParamDeletes:    paramDeletes,
				HeaderOverrides: headerOverrides,
				HeaderDeletes:   headerDeletes,
			}
			if isPassthrough {
				passthrough = append(passthrough, cand)
			} else {
				crossProto = append(crossProto, cand)
			}
		}
	}

	if len(passthrough) == 0 && len(crossProto) == 0 {
		return nil
	}
	out := make([]domain.Candidate, 0, len(passthrough)+len(crossProto))
	out = append(out, passthrough...)
	out = append(out, crossProto...)
	return out
}

// ListModelsForGroups aggregates, deduplicates, and sorts available model names across the specified groups.
// If groupIDs is empty, models across all enabled groups are returned.
func (m *Manager) ListModelsForGroups(groupIDs []string) []string {
	snap := m.snap.Load()
	if snap == nil {
		return []string{}
	}

	var targetGroups []*domain.RouteGroup
	if len(groupIDs) == 0 {
		for _, g := range snap.allGroups {
			if g.Enabled {
				targetGroups = append(targetGroups, g)
			}
		}
	} else {
		seenGroups := make(map[string]struct{}, len(groupIDs))
		for _, idOrSlug := range groupIDs {
			g, ok := snap.findGroup(idOrSlug)
			if !ok || !g.Enabled {
				continue
			}
			if _, dup := seenGroups[g.ID]; dup {
				continue
			}
			seenGroups[g.ID] = struct{}{}
			targetGroups = append(targetGroups, g)
		}
	}

	modelSet := make(map[string]struct{})
	addGroupModel := func(g *domain.RouteGroup, name string) {
		name = strings.TrimSpace(name)
		if name == "" || hasWildcard(name) {
			return
		}
		if len(g.ModelAllowlist) > 0 && !MatchesModelAllowlist(g.ModelAllowlist, name) {
			return
		}
		modelSet[name] = struct{}{}
	}

	for _, g := range targetGroups {
		explicitKeyBindings := buildExplicitKeyBindings(g)
		upstreamBindings := buildUpstreamBindings(g)

		for _, u := range snap.orderedCandidateUpstreams(g) {
			if u == nil || !u.Enabled {
				continue
			}
			upBinding, hasUpBinding := upstreamBindings[u.ID]

			var effectiveKeys []*domain.UpstreamKey
			for i := range u.Keys {
				k := &u.Keys[i]
				if !k.Enabled {
					continue
				}
				if _, _, included := resolveKeyMembership(g.ID, k, explicitKeyBindings, hasUpBinding); included {
					effectiveKeys = append(effectiveKeys, k)
				}
			}

			if len(effectiveKeys) == 0 {
				if hasUpBinding && len(u.Keys) == 0 {
					for _, model := range u.SupportedModels {
						addGroupModel(g, model)
					}
					for alias := range u.ModelAliases {
						addGroupModel(g, alias)
					}
					for alias := range upBinding.ModelRewrites {
						addGroupModel(g, alias)
					}
				}
				continue
			}

			var groupRewrites map[string]string
			if hasUpBinding {
				groupRewrites = upBinding.ModelRewrites
			}

			keyAllows := func(requested string) bool {
				requested = strings.TrimSpace(requested)
				if requested == "" {
					return false
				}
				upstreamModel, _ := resolveModelRewrite(requested, groupRewrites, u.ModelAliases)
				for _, k := range effectiveKeys {
					if len(k.ModelAllowlist) == 0 ||
						MatchesModelAllowlist(k.ModelAllowlist, requested) ||
						(upstreamModel != requested && MatchesModelAllowlist(k.ModelAllowlist, upstreamModel)) {
						return true
					}
				}
				return false
			}

			for _, model := range u.SupportedModels {
				if keyAllows(model) {
					addGroupModel(g, model)
				}
			}
			for alias := range u.ModelAliases {
				if keyAllows(alias) {
					addGroupModel(g, alias)
				}
			}
			if hasUpBinding {
				for alias := range upBinding.ModelRewrites {
					if keyAllows(alias) {
						addGroupModel(g, alias)
					}
				}
			}
			for _, k := range effectiveKeys {
				for _, m := range k.ModelAllowlist {
					trimmed := strings.TrimSpace(m)
					if trimmed == "" || hasWildcard(trimmed) {
						continue
					}
					if len(u.SupportedModels) == 0 || MatchesModelAllowlist(u.SupportedModels, trimmed) {
						addGroupModel(g, trimmed)
					}
				}
			}
		}
	}

	out := make([]string, 0, len(modelSet))
	for model := range modelSet {
		out = append(out, model)
	}
	sort.Strings(out)
	return out
}

// MatchesModel reports whether model matches pattern using exact equality first, then doublestar wildcard matching.
func MatchesModel(pattern, model string) bool {
	pat := strings.TrimSpace(pattern)
	val := strings.TrimSpace(model)
	if pat == "" || val == "" {
		return false
	}
	if strings.EqualFold(pat, val) {
		return true
	}
	if !hasWildcard(pat) {
		return false
	}
	ok, err := doublestar.Match(strings.ToLower(pat), strings.ToLower(val))
	return err == nil && ok
}

// MatchesModelAllowlist returns true if allowlist is empty (unrestricted) or any pattern matches model.
func MatchesModelAllowlist(allowlist []string, model string) bool {
	if len(allowlist) == 0 {
		return true
	}
	// Exact matches first.
	for _, pat := range allowlist {
		if !hasWildcard(pat) && strings.EqualFold(strings.TrimSpace(pat), strings.TrimSpace(model)) {
			return true
		}
	}
	// Then doublestar wildcard matches.
	for _, pat := range allowlist {
		if hasWildcard(pat) && MatchesModel(pat, model) {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Internal snapshot & matching helpers
// -----------------------------------------------------------------------------

func (s *Snapshot) findGroup(idOrSlug string) (*domain.RouteGroup, bool) {
	idOrSlug = strings.TrimSpace(idOrSlug)
	if idOrSlug == "" {
		return nil, false
	}
	if g, ok := s.groupsByID[idOrSlug]; ok {
		return g, true
	}
	if g, ok := s.groupsBySlug[idOrSlug]; ok {
		return g, true
	}
	return nil, false
}

func (s *Snapshot) matchPrice(model string) (domain.ModelPrice, bool) {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if normalized == "" {
		return domain.ModelPrice{}, false
	}

	if p, ok := s.matchPriceNormalized(normalized); ok {
		return p, true
	}
	// Retry bare model name if upstream uses provider-prefixed format (e.g. "anthropic/claude-sonnet-4").
	if idx := strings.LastIndex(normalized, "/"); idx >= 0 && idx+1 < len(normalized) {
		if p, ok := s.matchPriceNormalized(normalized[idx+1:]); ok {
			return p, true
		}
	}
	return domain.ModelPrice{}, false
}

func (s *Snapshot) matchPriceNormalized(lowerModel string) (domain.ModelPrice, bool) {
	// Exact match takes strict precedence over wildcards.
	if p, ok := s.pricesExact[lowerModel]; ok {
		return p, true
	}
	// Strip standard snapshot date suffix (-YYYYMMDD or -YYYY-MM-DD) before falling back to wildcards.
	if base, ok := stripModelDateSuffix(lowerModel); ok {
		if p, ok := s.pricesExact[base]; ok {
			return p, true
		}
	}
	for _, cp := range s.pricesWildcard {
		if ok, err := doublestar.Match(cp.patternLower, lowerModel); err == nil && ok {
			return cp.price, true
		}
	}
	return domain.ModelPrice{}, false
}

func isASCIIDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func stripModelDateSuffix(lowerModel string) (string, bool) {
	// Match "-20YY-MM-DD" (11 chars)
	if n := len(lowerModel); n > 11 && lowerModel[n-11] == '-' && lowerModel[n-6] == '-' && lowerModel[n-3] == '-' {
		yr, mo, dy := lowerModel[n-10:n-6], lowerModel[n-5:n-3], lowerModel[n-2:]
		if strings.HasPrefix(yr, "20") && isASCIIDigits(yr) && isASCIIDigits(mo) && isASCIIDigits(dy) {
			return lowerModel[:n-11], true
		}
	}
	// Match "-20YYMMDD" (9 chars)
	if n := len(lowerModel); n > 9 && lowerModel[n-9] == '-' {
		ymd := lowerModel[n-8:]
		if strings.HasPrefix(ymd, "20") && isASCIIDigits(ymd) {
			return lowerModel[:n-9], true
		}
	}
	return "", false
}

func resolveModelRewrite(requested string, groupRewrites, upstreamAliases map[string]string) (string, bool) {
	if target, ok := matchRewriteMap(groupRewrites, requested); ok {
		return target, true
	}
	if target, ok := matchRewriteMap(upstreamAliases, requested); ok {
		return target, true
	}
	return requested, false
}

// matchRewriteMap looks up requested in rewrites prioritizing exact match over doublestar wildcards,
// and more specific wildcards over broader wildcards deterministically.
func matchRewriteMap(rewrites map[string]string, requested string) (string, bool) {
	if len(rewrites) == 0 {
		return "", false
	}
	// 1. Exact case-sensitive match.
	if target, ok := rewrites[requested]; ok && strings.TrimSpace(target) != "" {
		return strings.TrimSpace(target), true
	}
	// 2. Exact case-insensitive match (non-wildcard keys).
	lowerReq := strings.ToLower(requested)
	for pat, target := range rewrites {
		if !hasWildcard(pat) && strings.ToLower(strings.TrimSpace(pat)) == lowerReq && strings.TrimSpace(target) != "" {
			return strings.TrimSpace(target), true
		}
	}
	// 3. Wildcard match via doublestar, picking highest specificity then longest pattern then lexicographically smallest.
	var (
		bestPattern string
		bestTarget  string
		bestSpec    = -1
		matched     bool
	)
	for pat, target := range rewrites {
		trimmedPat := strings.TrimSpace(pat)
		trimmedTarget := strings.TrimSpace(target)
		if trimmedPat == "" || trimmedTarget == "" || !hasWildcard(trimmedPat) {
			continue
		}
		lowerPat := strings.ToLower(trimmedPat)
		ok, err := doublestar.Match(lowerPat, lowerReq)
		if err != nil || !ok {
			continue
		}
		spec := patternSpecificity(lowerPat)
		if !matched ||
			spec > bestSpec ||
			(spec == bestSpec && len(lowerPat) > len(bestPattern)) ||
			(spec == bestSpec && len(lowerPat) == len(bestPattern) && lowerPat < bestPattern) {
			matched = true
			bestSpec = spec
			bestPattern = lowerPat
			bestTarget = trimmedTarget
		}
	}
	return bestTarget, matched
}

func hasWildcard(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[{\\")
}

func patternSpecificity(pattern string) int {
	n := 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*', '?', '[', ']', '{', '}', '\\':
		default:
			n++
		}
	}
	return n
}

func (s *Snapshot) orderedCandidateUpstreams(group *domain.RouteGroup) []*domain.Upstream {
	seen := make(map[string]struct{}, len(s.allUpstreams))
	out := make([]*domain.Upstream, 0, len(s.allUpstreams))
	if group != nil {
		for _, b := range group.Bindings {
			uid := strings.TrimSpace(b.UpstreamID)
			if uid == "" {
				continue
			}
			if _, dup := seen[uid]; dup {
				continue
			}
			if u, ok := s.upstreamsByID[uid]; ok && u != nil {
				seen[uid] = struct{}{}
				out = append(out, u)
			}
		}
	}
	for _, u := range s.allUpstreams {
		if u == nil {
			continue
		}
		if _, dup := seen[u.ID]; dup {
			continue
		}
		seen[u.ID] = struct{}{}
		out = append(out, u)
	}
	return out
}

func buildExplicitKeyBindings(g *domain.RouteGroup) map[string]domain.GroupKeyBinding {
	if g == nil || len(g.KeyBindings) == 0 {
		return nil
	}
	out := make(map[string]domain.GroupKeyBinding, len(g.KeyBindings))
	for _, kb := range g.KeyBindings {
		kid := strings.TrimSpace(kb.UpstreamKeyID)
		if kid == "" {
			continue
		}
		if _, dup := out[kid]; !dup {
			out[kid] = kb
		}
	}
	return out
}

func buildUpstreamBindings(g *domain.RouteGroup) map[string]domain.GroupUpstreamBinding {
	if g == nil || len(g.Bindings) == 0 {
		return nil
	}
	out := make(map[string]domain.GroupUpstreamBinding, len(g.Bindings))
	for _, b := range g.Bindings {
		uid := strings.TrimSpace(b.UpstreamID)
		if uid == "" {
			continue
		}
		if _, dup := out[uid]; !dup {
			out[uid] = b
		}
	}
	return out
}

func resolveKeyMembership(
	groupID string,
	k *domain.UpstreamKey,
	explicitKeyBindings map[string]domain.GroupKeyBinding,
	hasUpBinding bool,
) (kb domain.GroupKeyBinding, hasKeyBinding bool, included bool) {
	if k == nil {
		return domain.GroupKeyBinding{}, false, false
	}
	if b, ok := explicitKeyBindings[k.ID]; ok {
		return b, true, true
	}
	if groupID != "" && containsString(k.GroupIDs, groupID) {
		return domain.GroupKeyBinding{GroupID: groupID, UpstreamKeyID: k.ID}, true, true
	}
	if hasUpBinding && len(k.GroupIDs) == 0 {
		return domain.GroupKeyBinding{}, false, true
	}
	return domain.GroupKeyBinding{}, false, false
}

func containsString(items []string, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, item := range items {
		if strings.TrimSpace(item) == target {
			return true
		}
	}
	return false
}

func hasKeyBinding(bindings []domain.GroupKeyBinding, keyID string) bool {
	keyID = strings.TrimSpace(keyID)
	for _, kb := range bindings {
		if strings.TrimSpace(kb.UpstreamKeyID) == keyID {
			return true
		}
	}
	return false
}

func fallbackModelPrice(model string) domain.ModelPrice {
	lower := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(lower, "claude"):
		return domain.ModelPrice{
			ModelPattern:     model,
			Vendor:           "anthropic",
			InputPerMillion:  3.0,
			OutputPerMillion: 15.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		}
	case strings.Contains(lower, "gpt") || strings.HasPrefix(lower, "o1") || strings.HasPrefix(lower, "o3") || strings.HasPrefix(lower, "o4"):
		return domain.ModelPrice{
			ModelPattern:     model,
			Vendor:           "openai",
			InputPerMillion:  2.0,
			OutputPerMillion: 8.0,
			CacheReadRatio:   0.5,
			CacheWriteRatio:  1.0,
		}
	case strings.Contains(lower, "gemini"):
		return domain.ModelPrice{
			ModelPattern:     model,
			Vendor:           "gemini",
			InputPerMillion:  1.25,
			OutputPerMillion: 10.0,
			CacheReadRatio:   0.25,
			CacheWriteRatio:  1.0,
		}
	default:
		return domain.ModelPrice{
			ModelPattern:     model,
			Vendor:           "default",
			InputPerMillion:  2.0,
			OutputPerMillion: 8.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		}
	}
}

func cloneRouteGroup(g domain.RouteGroup) *domain.RouteGroup {
	cp := g
	if len(g.ModelAllowlist) > 0 {
		cp.ModelAllowlist = append([]string(nil), g.ModelAllowlist...)
	} else {
		cp.ModelAllowlist = []string{}
	}
	if len(g.FallbackGroupIDs) > 0 {
		cp.FallbackGroupIDs = append([]string(nil), g.FallbackGroupIDs...)
	} else {
		cp.FallbackGroupIDs = []string{}
	}
	if len(g.ModelFallbacks) > 0 {
		cp.ModelFallbacks = make(map[string][]string, len(g.ModelFallbacks))
		for k, vals := range g.ModelFallbacks {
			if len(vals) > 0 {
				cp.ModelFallbacks[k] = append([]string(nil), vals...)
			} else {
				cp.ModelFallbacks[k] = []string{}
			}
		}
	} else {
		cp.ModelFallbacks = map[string][]string{}
	}
	if len(g.ContextFallbacks) > 0 {
		cp.ContextFallbacks = cloneStringMap(g.ContextFallbacks)
	} else {
		cp.ContextFallbacks = map[string]string{}
	}
	cp.Bindings = make([]domain.GroupUpstreamBinding, len(g.Bindings))
	for i, b := range g.Bindings {
		bc := b
		if b.PriorityOverride != nil {
			v := *b.PriorityOverride
			bc.PriorityOverride = &v
		}
		if b.WeightOverride != nil {
			v := *b.WeightOverride
			bc.WeightOverride = &v
		}
		if len(b.ModelRewrites) > 0 {
			bc.ModelRewrites = cloneStringMap(b.ModelRewrites)
		} else {
			bc.ModelRewrites = map[string]string{}
		}
		if len(b.ParamOverrides) > 0 {
			bc.ParamOverrides = cloneAnyMap(b.ParamOverrides)
		} else {
			bc.ParamOverrides = map[string]any{}
		}
		if len(b.ParamDeletes) > 0 {
			bc.ParamDeletes = append([]string(nil), b.ParamDeletes...)
		} else {
			bc.ParamDeletes = []string{}
		}
		if len(b.HeaderOverrides) > 0 {
			bc.HeaderOverrides = cloneStringMap(b.HeaderOverrides)
		} else {
			bc.HeaderOverrides = map[string]string{}
		}
		if len(b.HeaderDeletes) > 0 {
			bc.HeaderDeletes = append([]string(nil), b.HeaderDeletes...)
		} else {
			bc.HeaderDeletes = []string{}
		}
		cp.Bindings[i] = bc
	}
	cp.KeyBindings = make([]domain.GroupKeyBinding, len(g.KeyBindings))
	for i, kb := range g.KeyBindings {
		kbc := kb
		if kb.PriorityOverride != nil {
			v := *kb.PriorityOverride
			kbc.PriorityOverride = &v
		}
		if kb.WeightOverride != nil {
			v := *kb.WeightOverride
			kbc.WeightOverride = &v
		}
		cp.KeyBindings[i] = kbc
	}
	return &cp
}

func cloneUpstream(u domain.Upstream) *domain.Upstream {
	cp := u
	if len(u.ExtraHeaders) > 0 {
		cp.ExtraHeaders = cloneStringMap(u.ExtraHeaders)
	} else {
		cp.ExtraHeaders = map[string]string{}
	}
	if len(u.SupportedModels) > 0 {
		cp.SupportedModels = append([]string(nil), u.SupportedModels...)
	} else {
		cp.SupportedModels = []string{}
	}
	if len(u.ModelAliases) > 0 {
		cp.ModelAliases = cloneStringMap(u.ModelAliases)
	} else {
		cp.ModelAliases = map[string]string{}
	}
	if len(u.ParamOverrides) > 0 {
		cp.ParamOverrides = cloneAnyMap(u.ParamOverrides)
	} else {
		cp.ParamOverrides = map[string]any{}
	}
	if len(u.ParamDeletes) > 0 {
		cp.ParamDeletes = append([]string(nil), u.ParamDeletes...)
	} else {
		cp.ParamDeletes = []string{}
	}
	if len(u.HeaderOverrides) > 0 {
		cp.HeaderOverrides = cloneStringMap(u.HeaderOverrides)
	} else {
		cp.HeaderOverrides = map[string]string{}
	}
	if len(u.HeaderDeletes) > 0 {
		cp.HeaderDeletes = append([]string(nil), u.HeaderDeletes...)
	} else {
		cp.HeaderDeletes = []string{}
	}
	if len(u.DisabledCapabilities) > 0 {
		cp.DisabledCapabilities = append([]domain.Capability(nil), u.DisabledCapabilities...)
	} else {
		cp.DisabledCapabilities = []domain.Capability{}
	}
	if u.SyncConfig.LastSyncedAt != nil {
		t := *u.SyncConfig.LastSyncedAt
		cp.SyncConfig.LastSyncedAt = &t
	}
	cp.Keys = make([]domain.UpstreamKey, len(u.Keys))
	for i, k := range u.Keys {
		kc := k
		if k.PriorityOverride != nil {
			v := *k.PriorityOverride
			kc.PriorityOverride = &v
		}
		if k.WeightOverride != nil {
			v := *k.WeightOverride
			kc.WeightOverride = &v
		}
		if len(k.ModelAllowlist) > 0 {
			kc.ModelAllowlist = append([]string(nil), k.ModelAllowlist...)
		} else {
			kc.ModelAllowlist = []string{}
		}
		if len(k.ModelSyncExclusions) > 0 {
			kc.ModelSyncExclusions = append([]string(nil), k.ModelSyncExclusions...)
		} else {
			kc.ModelSyncExclusions = []string{}
		}
		if len(k.DisabledCapabilities) > 0 {
			kc.DisabledCapabilities = append([]domain.Capability(nil), k.DisabledCapabilities...)
		} else {
			kc.DisabledCapabilities = []domain.Capability{}
		}
		if len(k.GroupIDs) > 0 {
			kc.GroupIDs = append([]string(nil), k.GroupIDs...)
		} else {
			kc.GroupIDs = []string{}
		}
		if k.RatioSyncedAt != nil {
			t := *k.RatioSyncedAt
			kc.RatioSyncedAt = &t
		}
		cp.Keys[i] = kc
	}
	return &cp
}

func cloneClientKey(ck domain.ClientKey) *domain.ClientKey {
	cp := ck
	if len(ck.AllowedGroupIDs) > 0 {
		cp.AllowedGroupIDs = append([]string(nil), ck.AllowedGroupIDs...)
	} else {
		cp.AllowedGroupIDs = []string{}
	}
	if len(ck.ModelAllowlist) > 0 {
		cp.ModelAllowlist = append([]string(nil), ck.ModelAllowlist...)
	} else {
		cp.ModelAllowlist = []string{}
	}
	if ck.LastUsedAt != nil {
		t := *ck.LastUsedAt
		cp.LastUsedAt = &t
	}
	return &cp
}

func cloneErrorRule(r domain.ErrorRule) domain.ErrorRule {
	cp := r
	if len(r.StatusCodes) > 0 {
		cp.StatusCodes = append([]int(nil), r.StatusCodes...)
	} else {
		cp.StatusCodes = []int{}
	}
	return cp
}

func cloneStringMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func cloneAnyMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = cloneAnyValue(v)
	}
	return dst
}

func cloneAnyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneAnyMap(x)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = cloneAnyValue(elem)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

func matchFallbackModelList(fallbacks map[string][]string, requested string) ([]string, bool) {
	if len(fallbacks) == 0 {
		return nil, false
	}
	hasNonEmpty := func(list []string) bool {
		for _, item := range list {
			if strings.TrimSpace(item) != "" {
				return true
			}
		}
		return false
	}

	// 1. Exact case-sensitive match.
	if list, ok := fallbacks[requested]; ok && hasNonEmpty(list) {
		return list, true
	}

	// 2. Exact case-insensitive match (non-wildcard keys), deterministic tie-break.
	lowerReq := strings.ToLower(requested)
	var (
		exactPat  string
		exactList []string
		foundEx   bool
	)
	for pat, list := range fallbacks {
		trimmedPat := strings.TrimSpace(pat)
		if trimmedPat == "" || hasWildcard(trimmedPat) || !hasNonEmpty(list) {
			continue
		}
		if strings.ToLower(trimmedPat) == lowerReq {
			if !foundEx || trimmedPat < exactPat {
				foundEx = true
				exactPat = trimmedPat
				exactList = list
			}
		}
	}
	if foundEx {
		return exactList, true
	}

	// 3. Wildcard match via doublestar: highest specificity -> longest -> lexicographically smallest.
	var (
		bestPattern string
		bestList    []string
		bestSpec    = -1
		matched     bool
	)
	for pat, list := range fallbacks {
		trimmedPat := strings.TrimSpace(pat)
		if trimmedPat == "" || !hasWildcard(trimmedPat) || !hasNonEmpty(list) {
			continue
		}
		lowerPat := strings.ToLower(trimmedPat)
		ok, err := doublestar.Match(lowerPat, lowerReq)
		if err != nil || !ok {
			continue
		}
		spec := patternSpecificity(lowerPat)
		if !matched ||
			spec > bestSpec ||
			(spec == bestSpec && len(lowerPat) > len(bestPattern)) ||
			(spec == bestSpec && len(lowerPat) == len(bestPattern) && lowerPat < bestPattern) {
			matched = true
			bestSpec = spec
			bestPattern = lowerPat
			bestList = list
		}
	}
	return bestList, matched
}

func mergeCandidateOverrides(
	u *domain.Upstream,
	b domain.GroupUpstreamBinding,
	hasBinding bool,
) (paramOverrides map[string]any, paramDeletes []string, headerOverrides map[string]string, headerDeletes []string) {
	// Merge ParamDeletes (preserving order, deduplicated).
	if len(u.ParamDeletes) > 0 || (hasBinding && len(b.ParamDeletes) > 0) {
		seen := make(map[string]struct{}, len(u.ParamDeletes)+len(b.ParamDeletes))
		addDel := func(items []string) {
			for _, raw := range items {
				k := strings.TrimSpace(raw)
				if k == "" {
					continue
				}
				if _, dup := seen[k]; dup {
					continue
				}
				seen[k] = struct{}{}
				paramDeletes = append(paramDeletes, k)
			}
		}
		addDel(u.ParamDeletes)
		if hasBinding {
			addDel(b.ParamDeletes)
		}
	}

	// Merge ParamOverrides (Binding overrides Upstream; Binding ParamDeletes remove inherited Upstream overrides).
	if len(u.ParamOverrides) > 0 || (hasBinding && len(b.ParamOverrides) > 0) {
		paramOverrides = make(map[string]any, len(u.ParamOverrides)+len(b.ParamOverrides))
		for k, v := range u.ParamOverrides {
			paramOverrides[k] = cloneAnyValue(v)
		}
		if hasBinding {
			for _, raw := range b.ParamDeletes {
				delKey := strings.TrimSpace(raw)
				if delKey == "" {
					continue
				}
				delete(paramOverrides, delKey)
				delete(paramOverrides, "?"+delKey)
			}
			for k, v := range b.ParamOverrides {
				if !strings.HasPrefix(k, "?") {
					delete(paramOverrides, "?"+k)
				}
				paramOverrides[k] = cloneAnyValue(v)
			}
		}
		if len(paramOverrides) == 0 {
			paramOverrides = nil
		}
	}

	// Merge HeaderDeletes (case-insensitive dedup, preserving order).
	if len(u.HeaderDeletes) > 0 || (hasBinding && len(b.HeaderDeletes) > 0) {
		seen := make(map[string]struct{}, len(u.HeaderDeletes)+len(b.HeaderDeletes))
		addDel := func(items []string) {
			for _, raw := range items {
				k := strings.TrimSpace(raw)
				if k == "" {
					continue
				}
				lower := strings.ToLower(k)
				if _, dup := seen[lower]; dup {
					continue
				}
				seen[lower] = struct{}{}
				headerDeletes = append(headerDeletes, k)
			}
		}
		addDel(u.HeaderDeletes)
		if hasBinding {
			addDel(b.HeaderDeletes)
		}
	}

	// Merge HeaderOverrides (Binding overrides Upstream case-insensitively; Binding HeaderDeletes remove inherited Upstream overrides).
	if len(u.HeaderOverrides) > 0 || (hasBinding && len(b.HeaderOverrides) > 0) {
		headerOverrides = make(map[string]string, len(u.HeaderOverrides)+len(b.HeaderOverrides))
		for k, v := range u.HeaderOverrides {
			headerOverrides[k] = v
		}
		if hasBinding {
			for _, raw := range b.HeaderDeletes {
				delPat := strings.TrimSpace(raw)
				if delPat == "" {
					continue
				}
				for existing := range headerOverrides {
					if matchesHeaderDeletePattern(delPat, existing) {
						delete(headerOverrides, existing)
					}
				}
			}
			for k, v := range b.HeaderOverrides {
				for existing := range headerOverrides {
					if strings.EqualFold(existing, k) && existing != k {
						delete(headerOverrides, existing)
					}
				}
				headerOverrides[k] = v
			}
		}
		if len(headerOverrides) == 0 {
			headerOverrides = nil
		}
	}

	return paramOverrides, paramDeletes, headerOverrides, headerDeletes
}

func matchesHeaderDeletePattern(pattern, headerName string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	hdr := strings.ToLower(strings.TrimSpace(headerName))
	if pat == "" || hdr == "" {
		return false
	}
	if pat == hdr {
		return true
	}
	if hasWildcard(pat) {
		ok, err := doublestar.Match(pat, hdr)
		return err == nil && ok
	}
	return false
}
