package upstreamsync

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/yreidev/vernier/internal/domain"
)

// GroupPreviewAction describes how syncing a New-API upstream group will affect local keys.
type GroupPreviewAction string

const (
	ActionCreate        GroupPreviewAction = "create"
	ActionUpdateManaged GroupPreviewAction = "update_managed"
	ActionAdoptExisting GroupPreviewAction = "adopt_existing"
)

// GroupBindMode controls how a synced managed key is attached to local RouteGroups.
type GroupBindMode string

const (
	BindAutoSameName GroupBindMode = "auto_same_name"
	BindTargetGroup  GroupBindMode = "target_group"
	BindNone         GroupBindMode = "none"
)

// NewAPIPreviewInput specifies optional temporary or savable credentials for previewing New-API groups.
type NewAPIPreviewInput struct {
	MgmtUserID      string
	MgmtToken       string
	SaveCredentials bool
}

// NewAPIGroupPreviewItem represents a single upstream group discovered during New-API preview.
type NewAPIGroupPreviewItem struct {
	Name               string
	Description        string
	Ratio              float64
	IsAuto             bool
	ModelCount         int
	Models             []string
	DetectedProtocols  []domain.Protocol
	Action             GroupPreviewAction
	ManagedKeyID       string
	AdoptableTokenID   *int64
	AdoptableTokenName string
}

// NewAPIPreviewResult summarizes all available groups on a New-API / Veloera upstream.
type NewAPIPreviewResult struct {
	UpstreamID       string
	DefaultUserGroup string
	Groups           []NewAPIGroupPreviewItem
}

// NewAPISyncSelection specifies one upstream group selected for synchronization.
type NewAPISyncSelection struct {
	UpstreamGroup  string
	BindMode       GroupBindMode
	TargetGroupID  string
	SelectedModels []string
}

// NewAPISyncInput specifies parameters for executing managed New-API group synchronization.
type NewAPISyncInput struct {
	MgmtUserID            string
	MgmtToken             string
	SaveCredentials       bool
	AdoptExistingTokens   bool
	DefaultMaxConcurrency int
	Groups                []NewAPISyncSelection
}

// NewAPISyncItemResult records the synchronization result of one upstream group.
type NewAPISyncItemResult struct {
	UpstreamGroup  string
	KeyID          string
	KeyName        string
	Action         string
	Multiplier     float64
	ModelCount     int
	BoundGroupID   string
	BoundGroupName string
	Error          string
}

// NewAPISyncResult summarizes a New-API group synchronization run.
type NewAPISyncResult struct {
	UpstreamID    string
	CreatedKeys   int
	UpdatedKeys   int
	AdoptedKeys   int
	CreatedGroups int
	Items         []NewAPISyncItemResult
}

type newAPIRemoteSnapshot struct {
	defaultUserGroup string
	groups           map[string]newAPIGroupMeta
	pricing          *newAPIPricingData
	tokens           []newAPITokenItem
}

func (s *Service) loadNewAPIRemoteSnapshot(
	ctx context.Context,
	upstream *domain.Upstream,
	mgmtToken string,
	mgmtUserID string,
) (*newAPIRemoteSnapshot, error) {
	defaultGroup, _ := s.fetchNewAPIUserSelf(ctx, upstream.BaseURL, upstream.ProxyURL, mgmtToken, mgmtUserID, upstream.ExtraHeaders)

	selfGroups, selfErr := s.fetchNewAPISelfGroups(ctx, upstream.BaseURL, upstream.ProxyURL, mgmtToken, mgmtUserID, upstream.ExtraHeaders)
	pricing, pricingErr := s.fetchNewAPIPricing(ctx, upstream.BaseURL, upstream.ProxyURL, mgmtToken, mgmtUserID, upstream.ExtraHeaders)
	if selfErr != nil && pricingErr != nil {
		return nil, selfErr
	}
	if selfErr != nil && len(selfGroups) == 0 {
		// If /api/user/self/groups failed with auth/HTTP error, surface it instead of silently masking bad credentials.
		return nil, selfErr
	}

	tokens, tokErr := s.fetchNewAPITokens(ctx, upstream.BaseURL, upstream.ProxyURL, mgmtToken, mgmtUserID, upstream.ExtraHeaders)
	if tokErr != nil {
		return nil, tokErr
	}

	mergedGroups := make(map[string]newAPIGroupMeta)
	for k, v := range selfGroups {
		mergedGroups[k] = v
	}
	if pricing != nil {
		for k, v := range pricing.GroupRatios {
			if existing, ok := mergedGroups[k]; ok {
				if existing.Description == "" && v.Description != "" {
					existing.Description = v.Description
					mergedGroups[k] = existing
				}
			} else {
				mergedGroups[k] = v
			}
		}
		for k, desc := range pricing.UsableGroups {
			if existing, ok := mergedGroups[k]; ok && existing.Description == "" && desc != "" {
				existing.Description = desc
				mergedGroups[k] = existing
			}
		}
	}

	return &newAPIRemoteSnapshot{
		defaultUserGroup: defaultGroup,
		groups:           mergedGroups,
		pricing:          pricing,
		tokens:           tokens,
	}, nil
}

func (s *Service) resolveNewAPIGroupModels(
	ctx context.Context,
	upstream *domain.Upstream,
	mgmtToken string,
	mgmtUserID string,
	group string,
	pricing *newAPIPricingData,
) ([]string, []domain.Protocol) {
	// 1. Prefer exact GET /api/user/models?group=<g> when supported by upstream.
	models, err := s.fetchNewAPIUserModels(ctx, upstream.BaseURL, upstream.ProxyURL, mgmtToken, mgmtUserID, upstream.ExtraHeaders, group)
	if err != nil || len(models) == 0 {
		// 2. Fallback to filtering /api/pricing where enable_groups contains <g> or is empty.
		models = filterPricingModelsForGroup(pricing, group)
	}

	var endpointTypes []string
	if pricing != nil {
		modelSet := make(map[string]struct{}, len(models))
		for _, m := range models {
			modelSet[m] = struct{}{}
		}
		for _, pm := range pricing.Models {
			if _, ok := modelSet[pm.ModelName]; ok || groupMatchesEnableGroups(group, pm.EnableGroups) {
				endpointTypes = append(endpointTypes, pm.EndpointTypes...)
			}
		}
	}
	protocols := inferProtocolsFromEndpoints(endpointTypes, upstream.Protocol)
	return dedupAndSortStrings(models), protocols
}

func filterPricingModelsForGroup(pricing *newAPIPricingData, group string) []string {
	if pricing == nil {
		return []string{}
	}
	var out []string
	for _, m := range pricing.Models {
		if m.ModelName == "" {
			continue
		}
		if groupMatchesEnableGroups(group, m.EnableGroups) {
			out = append(out, m.ModelName)
		}
	}
	return dedupAndSortStrings(out)
}

func groupMatchesEnableGroups(group string, enableGroups []string) bool {
	if len(enableGroups) == 0 {
		return true
	}
	for _, eg := range enableGroups {
		if eg == group || strings.EqualFold(eg, group) {
			return true
		}
	}
	return false
}

// PreviewNewAPIGroups inspects an upstream's New-API groups, ratios, models, and token adoption plan.
func (s *Service) PreviewNewAPIGroups(ctx context.Context, upstreamID string, in NewAPIPreviewInput) (*NewAPIPreviewResult, error) {
	if s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	upstream, err := s.store.GetUpstream(ctx, strings.TrimSpace(upstreamID))
	if err != nil {
		return nil, ErrNotFound
	}

	mgmtUserID := strings.TrimSpace(in.MgmtUserID)
	if mgmtUserID == "" {
		mgmtUserID = strings.TrimSpace(upstream.MgmtUserID)
	}
	mgmtToken := strings.TrimSpace(in.MgmtToken)
	if mgmtToken == "" {
		mgmtToken = strings.TrimSpace(upstream.MgmtTokenPlain)
	}
	if mgmtToken == "" {
		return nil, fmt.Errorf("%w: 请填写 New-API 系统访问令牌（System Access Token）后再读取上游分组", ErrInvalidInput)
	}

	if in.SaveCredentials && (strings.TrimSpace(in.MgmtUserID) != "" || strings.TrimSpace(in.MgmtToken) != "") {
		if _, err := s.store.UpdateUpstreamMgmtAuthAndSync(ctx, upstream.ID, mgmtUserID, mgmtToken, nil); err != nil {
			return nil, err
		}
		s.reloadRouting(ctx)
	}

	snap, err := s.loadNewAPIRemoteSnapshot(ctx, upstream, mgmtToken, mgmtUserID)
	if err != nil {
		return nil, err
	}

	claimedTokenIDs := collectClaimedTokenIDs(upstream.Keys, snap.tokens)
	groupNames := sortedGroupNames(snap.groups)

	items := make([]NewAPIGroupPreviewItem, 0, len(groupNames))
	for _, gName := range groupNames {
		meta := snap.groups[gName]
		models, protocols := s.resolveNewAPIGroupModels(ctx, upstream, mgmtToken, mgmtUserID, gName, snap.pricing)

		item := NewAPIGroupPreviewItem{
			Name:              gName,
			Description:       meta.Description,
			Ratio:             meta.Ratio,
			IsAuto:            meta.IsAuto,
			ModelCount:        len(models),
			Models:            models,
			DetectedProtocols: protocols,
			Action:            ActionCreate,
		}

		if mk := findLocalManagedKeyForGroup(upstream.Keys, gName, snap.tokens); mk != nil {
			item.Action = ActionUpdateManaged
			item.ManagedKeyID = mk.ID
		} else if tok := findAdoptableTokenForGroup(snap.tokens, gName, snap.defaultUserGroup, claimedTokenIDs); tok != nil {
			id := tok.ID
			item.Action = ActionAdoptExisting
			item.AdoptableTokenID = &id
			item.AdoptableTokenName = tok.Name
			claimedTokenIDs[tok.ID] = true
		}

		items = append(items, item)
	}

	return &NewAPIPreviewResult{
		UpstreamID:       upstream.ID,
		DefaultUserGroup: snap.defaultUserGroup,
		Groups:           items,
	}, nil
}

// SyncNewAPIGroups creates/adopts/updates managed upstream keys per selected New-API group,
// binds local route groups, merges supported models, and reloads the routing snapshot.
// Manual keys (ManagedSource == "") are strictly never modified or deleted.
func (s *Service) SyncNewAPIGroups(ctx context.Context, upstreamID string, in NewAPISyncInput) (*NewAPISyncResult, error) {
	if s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	upstream, err := s.store.GetUpstream(ctx, strings.TrimSpace(upstreamID))
	if err != nil {
		return nil, ErrNotFound
	}
	if len(in.Groups) == 0 {
		return nil, fmt.Errorf("%w: 请至少勾选一个要同步的上游分组", ErrInvalidInput)
	}

	newUser := strings.TrimSpace(in.MgmtUserID)
	newTok := strings.TrimSpace(in.MgmtToken)
	mgmtUserID := newUser
	if mgmtUserID == "" {
		mgmtUserID = strings.TrimSpace(upstream.MgmtUserID)
	}
	mgmtToken := newTok
	if mgmtToken == "" {
		mgmtToken = strings.TrimSpace(upstream.MgmtTokenPlain)
	}
	if mgmtToken == "" {
		return nil, fmt.Errorf("%w: 请填写 New-API 系统访问令牌（System Access Token）", ErrInvalidInput)
	}

	if in.SaveCredentials && (newUser != "" || newTok != "") {
		if _, err := s.store.UpdateUpstreamMgmtAuthAndSync(ctx, upstream.ID, mgmtUserID, mgmtToken, nil); err != nil {
			return nil, err
		}
		if refreshed, err := s.store.GetUpstream(ctx, upstream.ID); err == nil && refreshed != nil {
			upstream = refreshed
		}
	}

	now := s.now()
	snap, err := s.loadNewAPIRemoteSnapshot(ctx, upstream, mgmtToken, mgmtUserID)
	if err != nil {
		syncCfg := upstream.SyncConfig
		if syncCfg.IntervalMinutes <= 0 {
			syncCfg.IntervalMinutes = 60
		}
		syncCfg.LastSyncedAt = &now
		syncCfg.LastSyncStatus = "error"
		syncCfg.LastSyncMessage = domain.TruncateRunes(err.Error(), 200)
		_, _ = s.store.UpdateUpstreamMgmtAuthAndSync(ctx, upstream.ID, "", "", &syncCfg)
		return nil, err
	}

	localGroups, err := s.store.ListRouteGroups(ctx)
	if err != nil {
		return nil, err
	}

	defaultMaxConc := in.DefaultMaxConcurrency
	if defaultMaxConc <= 0 {
		defaultMaxConc = 10
	}

	claimedTokenIDs := collectClaimedTokenIDs(upstream.Keys, snap.tokens)

	// Union of all managed group models (seed with existing managed keys so unselected managed keys keep theirs).
	managedModelsUnion := make(map[string]struct{})
	for _, k := range upstream.Keys {
		if k.ManagedSource == "new_api" {
			for _, m := range k.ModelAllowlist {
				if strings.TrimSpace(m) != "" {
					managedModelsUnion[strings.TrimSpace(m)] = struct{}{}
				}
			}
		}
	}

	res := &NewAPISyncResult{
		UpstreamID: upstream.ID,
		Items:      make([]NewAPISyncItemResult, 0, len(in.Groups)),
	}

	var failedCount int

	for _, sel := range in.Groups {
		gName := strings.TrimSpace(sel.UpstreamGroup)
		if gName == "" {
			continue
		}

		meta, hasMeta := lookupGroupMeta(snap.groups, gName)
		if !hasMeta {
			meta = newAPIGroupMeta{
				Name:   gName,
				Ratio:  1.0,
				IsAuto: strings.EqualFold(gName, "auto"),
			}
		} else {
			gName = meta.Name
		}

		var baseModels []string
		if len(sel.SelectedModels) > 0 {
			baseModels = sel.SelectedModels
		} else {
			baseModels, _ = s.resolveNewAPIGroupModels(ctx, upstream, mgmtToken, mgmtUserID, gName, snap.pricing)
		}

		existingManaged := findLocalManagedKeyForGroup(upstream.Keys, gName, snap.tokens)
		var exclusions []string
		if existingManaged != nil {
			exclusions = existingManaged.ModelSyncExclusions
		}
		finalModels := applyModelSyncExclusions(baseModels, exclusions)

		var targetKey *domain.UpstreamKey
		var itemAction string
		var itemErr error

		if existingManaged != nil {
			// 1. Update existing managed key (NEVER touches manual keys where ManagedSource == "").
			cp := *existingManaged
			if !meta.IsAuto && meta.Ratio > 0 {
				cp.GroupMultiplier = meta.Ratio
			} else if cp.GroupMultiplier <= 0 {
				cp.GroupMultiplier = 1.0
			}
			cp.ModelAllowlist = finalModels
			cp.UpstreamGroup = gName
			cp.RatioSource = "new_api"
			cp.RatioSyncedAt = &now
			cp.GroupIDsSet = false
			cp.UpdatedAt = now
			if cp.ManagedTokenID == 0 {
				if tok := findMatchingNewAPIToken(&cp, snap.tokens); tok != nil {
					cp.ManagedTokenID = tok.ID
				}
			}

			if err := s.store.UpdateUpstreamKey(ctx, &cp); err != nil {
				itemErr = err
			} else {
				targetKey = &cp
				itemAction = "updated"
				res.UpdatedKeys++
				updateKeyInSlice(upstream.Keys, cp)
			}
		} else if in.AdoptExistingTokens {
			if adoptTok := findAdoptableTokenForGroup(snap.tokens, gName, snap.defaultUserGroup, claimedTokenIDs); adoptTok != nil {
				// 2. Adopt existing enabled upstream token for this group.
				secret, secErr := s.fetchNewAPITokenPlainSecret(
					ctx,
					upstream.BaseURL,
					upstream.ProxyURL,
					mgmtToken,
					mgmtUserID,
					upstream.ExtraHeaders,
					adoptTok.ID,
					adoptTok.Key,
				)
				if secErr != nil {
					itemErr = secErr
				} else {
					keyName := adoptTok.Name
					if keyName == "" {
						keyName = "vernier [" + gName + "]"
					}
					nk := &domain.UpstreamKey{
						ID:                  domain.NewID("uk"),
						UpstreamID:          upstream.ID,
						Name:                keyName,
						SecretPlain:         secret,
						SecretHint:          domain.MaskSecret(secret),
						MaxConcurrency:      defaultMaxConc,
						ModelAllowlist:      finalModels,
						ModelSyncExclusions: []string{},
						GroupIDs:            []string{},
						UpstreamGroup:       gName,
						GroupMultiplier:     1.0,
						ManagedSource:       "new_api",
						ManagedTokenID:      adoptTok.ID,
						RatioSource:         "new_api",
						RatioSyncedAt:       &now,
						Enabled:             true,
						CreatedAt:           now,
						UpdatedAt:           now,
					}
					if !meta.IsAuto && meta.Ratio > 0 {
						nk.GroupMultiplier = meta.Ratio
					}
					if err := s.store.CreateUpstreamKey(ctx, nk); err != nil {
						itemErr = err
					} else {
						claimedTokenIDs[adoptTok.ID] = true
						targetKey = nk
						itemAction = "adopted"
						res.AdoptedKeys++
						upstream.Keys = append(upstream.Keys, *nk)
					}
				}
			}
		}

		if targetKey == nil && itemErr == nil {
			// 3. Create a brand-new unlimited group token on New-API and read its plaintext sk-... key.
			createdTok, createErr := s.createNewAPIToken(ctx, upstream.BaseURL, upstream.ProxyURL, mgmtToken, mgmtUserID, upstream.ExtraHeaders, gName)
			if createErr != nil {
				itemErr = createErr
			} else {
				var tokID int64
				var tokKey string
				if createdTok != nil && createdTok.ID > 0 {
					tokID = createdTok.ID
					tokKey = createdTok.Key
				} else {
					refreshedTokens, listErr := s.fetchNewAPITokens(ctx, upstream.BaseURL, upstream.ProxyURL, mgmtToken, mgmtUserID, upstream.ExtraHeaders)
					if listErr != nil {
						itemErr = listErr
					} else {
						snap.tokens = refreshedTokens
						if located := locateNewlyCreatedToken(refreshedTokens, gName, "vernier ["+gName+"]", claimedTokenIDs); located != nil {
							tokID = located.ID
							tokKey = located.Key
						}
					}
				}
				if itemErr == nil {
					secret, secErr := s.fetchNewAPITokenPlainSecret(
						ctx,
						upstream.BaseURL,
						upstream.ProxyURL,
						mgmtToken,
						mgmtUserID,
						upstream.ExtraHeaders,
						tokID,
						tokKey,
					)
					if secErr != nil {
						itemErr = secErr
					} else {
						nk := &domain.UpstreamKey{
							ID:                  domain.NewID("uk"),
							UpstreamID:          upstream.ID,
							Name:                "vernier [" + gName + "]",
							SecretPlain:         secret,
							SecretHint:          domain.MaskSecret(secret),
							MaxConcurrency:      defaultMaxConc,
							ModelAllowlist:      finalModels,
							ModelSyncExclusions: []string{},
							GroupIDs:            []string{},
							UpstreamGroup:       gName,
							ManagedSource:       "new_api",
							ManagedTokenID:      tokID,
							RatioSource:         "new_api",
							RatioSyncedAt:       &now,
							GroupMultiplier:     1.0,
							Enabled:             true,
							CreatedAt:           now,
							UpdatedAt:           now,
						}
						if !meta.IsAuto && meta.Ratio > 0 {
							nk.GroupMultiplier = meta.Ratio
						}
						if err := s.store.CreateUpstreamKey(ctx, nk); err != nil {
							itemErr = err
						} else {
							if tokID > 0 {
								claimedTokenIDs[tokID] = true
							}
							targetKey = nk
							itemAction = "created"
							res.CreatedKeys++
							upstream.Keys = append(upstream.Keys, *nk)
						}
					}
				}
			}
		}

		effMult := meta.Ratio
		if meta.IsAuto || effMult <= 0 {
			effMult = 1.0
		}

		if itemErr != nil || targetKey == nil {
			failedCount++
			errMsg := "sync group failed"
			if itemErr != nil {
				errMsg = itemErr.Error()
			}
			res.Items = append(res.Items, NewAPISyncItemResult{
				UpstreamGroup: gName,
				Action:        "failed",
				Multiplier:    effMult,
				ModelCount:    len(finalModels),
				Error:         errMsg,
			})
			continue
		}

		for _, m := range finalModels {
			managedModelsUnion[m] = struct{}{}
		}

		var boundGroupID, boundGroupName string
		switch sel.BindMode {
		case BindAutoSameName:
			grp, created, bindErr := s.findOrCreateRouteGroupForUpstreamGroup(ctx, &localGroups, gName, upstream.Name, now)
			if bindErr == nil && grp != nil {
				if created {
					res.CreatedGroups++
				}
				mergedGIDs := mergeGroupID(targetKey.GroupIDs, grp.ID)
				if err := s.store.ReplaceKeyGroups(ctx, targetKey.ID, mergedGIDs); err == nil {
					targetKey.GroupIDs = mergedGIDs
					boundGroupID = grp.ID
					boundGroupName = grp.Name
				}
			}

		case BindTargetGroup:
			tid := strings.TrimSpace(sel.TargetGroupID)
			if tid != "" {
				if grp := findLocalGroupByIDOrSlug(localGroups, tid); grp != nil {
					mergedGIDs := mergeGroupID(targetKey.GroupIDs, grp.ID)
					if err := s.store.ReplaceKeyGroups(ctx, targetKey.ID, mergedGIDs); err == nil {
						targetKey.GroupIDs = mergedGIDs
						boundGroupID = grp.ID
						boundGroupName = grp.Name
					}
				}
			}
		}

		res.Items = append(res.Items, NewAPISyncItemResult{
			UpstreamGroup:  gName,
			KeyID:          targetKey.ID,
			KeyName:        targetKey.Name,
			Action:         itemAction,
			Multiplier:     effMult,
			ModelCount:     len(finalModels),
			BoundGroupID:   boundGroupID,
			BoundGroupName: boundGroupName,
		})
	}

	// Merge managed models union into Upstream.SupportedModels and persist SyncConfig status.
	latestUp, err := s.store.GetUpstream(ctx, upstream.ID)
	if err != nil || latestUp == nil {
		latestUp = upstream
	}
	mergedSupported := make([]string, 0, len(latestUp.SupportedModels)+len(managedModelsUnion))
	mergedSupported = append(mergedSupported, latestUp.SupportedModels...)
	for m := range managedModelsUnion {
		mergedSupported = append(mergedSupported, m)
	}
	latestUp.SupportedModels = dedupAndSortStrings(mergedSupported)
	if latestUp.UpstreamType == "" || latestUp.UpstreamType == domain.UpstreamTypeAuto {
		latestUp.UpstreamType = domain.UpstreamTypeNewAPI
	}

	syncCfg := latestUp.SyncConfig
	if syncCfg.IntervalMinutes <= 0 {
		syncCfg.IntervalMinutes = 60
	}
	syncCfg.LastSyncedAt = &now
	if failedCount > 0 && failedCount == len(in.Groups) {
		syncCfg.LastSyncStatus = "error"
	} else if failedCount > 0 {
		syncCfg.LastSyncStatus = "partial"
	} else {
		syncCfg.LastSyncStatus = "ok"
	}
	syncCfg.LastSyncMessage = fmt.Sprintf(
		"新建 %d / 认领 %d / 更新 %d 把受管密钥，新建 %d 个分组",
		res.CreatedKeys, res.AdoptedKeys, res.UpdatedKeys, res.CreatedGroups,
	)
	latestUp.SyncConfig = syncCfg
	latestUp.UpdatedAt = now
	// Ensure UpdateUpstream does not clear or overwrite encrypted mgmt_token.
	latestUp.ClearMgmtToken = false
	latestUp.MgmtTokenPlain = ""

	_ = s.store.UpdateUpstream(ctx, latestUp)
	_, _ = s.store.UpdateUpstreamMgmtAuthAndSync(ctx, latestUp.ID, "", "", &syncCfg)

	s.reloadRouting(ctx)
	return res, nil
}

// --- Internal Group & Key Helpers ---

func collectClaimedTokenIDs(keys []domain.UpstreamKey, tokens []newAPITokenItem) map[int64]bool {
	claimed := make(map[int64]bool)
	for i := range keys {
		if keys[i].ManagedTokenID > 0 {
			claimed[keys[i].ManagedTokenID] = true
		}
		if keys[i].SecretPlain != "" {
			for j := range tokens {
				exact, masked := matchTokenSecret(keys[i].SecretPlain, tokens[j].Key)
				if (exact || masked) && tokens[j].ID > 0 {
					claimed[tokens[j].ID] = true
				}
			}
		}
	}
	return claimed
}

func findLocalManagedKeyForGroup(keys []domain.UpstreamKey, group string, tokens []newAPITokenItem) *domain.UpstreamKey {
	tokenGroupByID := make(map[int64]string, len(tokens))
	for _, t := range tokens {
		if t.ID > 0 {
			tokenGroupByID[t.ID] = t.Group
		}
	}
	for i := range keys {
		k := &keys[i]
		if k.ManagedSource != "new_api" {
			continue
		}
		if strings.EqualFold(k.UpstreamGroup, group) {
			return k
		}
		if k.ManagedTokenID > 0 {
			if tg, ok := tokenGroupByID[k.ManagedTokenID]; ok && strings.EqualFold(tg, group) {
				return k
			}
		}
	}
	return nil
}

func findAdoptableTokenForGroup(tokens []newAPITokenItem, group, _ string, claimed map[int64]bool) *newAPITokenItem {
	for i := range tokens {
		t := &tokens[i]
		if t.Status != 1 || claimed[t.ID] {
			continue
		}
		if strings.EqualFold(t.Group, group) {
			return t
		}
	}
	return nil
}

func locateNewlyCreatedToken(tokens []newAPITokenItem, group, expectedName string, claimed map[int64]bool) *newAPITokenItem {
	var best *newAPITokenItem
	for i := range tokens {
		t := &tokens[i]
		if claimed[t.ID] || t.Status != 1 {
			continue
		}
		if strings.EqualFold(t.Group, group) && t.Name == expectedName {
			if best == nil || t.ID > best.ID {
				best = t
			}
		}
	}
	if best != nil {
		return best
	}
	for i := range tokens {
		t := &tokens[i]
		if claimed[t.ID] || t.Status != 1 {
			continue
		}
		if strings.EqualFold(t.Group, group) {
			if best == nil || t.ID > best.ID {
				best = t
			}
		}
	}
	return best
}

func applyModelSyncExclusions(models []string, exclusions []string) []string {
	if len(models) == 0 {
		return []string{}
	}
	excl := make(map[string]struct{}, len(exclusions))
	for _, e := range exclusions {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" {
			excl[e] = struct{}{}
		}
	}
	filtered := make([]string, 0, len(models))
	for _, m := range models {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" {
			continue
		}
		if _, blocked := excl[strings.ToLower(trimmed)]; blocked {
			continue
		}
		filtered = append(filtered, trimmed)
	}
	return dedupAndSortStrings(filtered)
}

func sortedGroupNames(groups map[string]newAPIGroupMeta) []string {
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		ai := groups[names[i]].IsAuto || strings.EqualFold(names[i], "auto")
		aj := groups[names[j]].IsAuto || strings.EqualFold(names[j], "auto")
		if ai != aj {
			return !ai
		}
		if names[i] == "default" || names[j] == "default" {
			return names[i] == "default"
		}
		return names[i] < names[j]
	})
	return names
}

// NormalizeGroupSlug normalizes an arbitrary upstream group name into a URL-safe slug.
func NormalizeGroupSlug(group string) string {
	g := strings.ToLower(strings.TrimSpace(group))
	if g == "default" {
		return "default"
	}
	var b strings.Builder
	prevDash := false
	for _, r := range g {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if r == '-' || r == '_' || unicode.IsSpace(r) || unicode.IsPunct(r) {
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "grp-" + domain.NewID("s")[:10]
	}
	return slug
}

func (s *Service) findOrCreateRouteGroupForUpstreamGroup(
	ctx context.Context,
	localGroups *[]domain.RouteGroup,
	upstreamGroup string,
	upstreamName string,
	ts time.Time,
) (*domain.RouteGroup, bool, error) {
	normSlug := NormalizeGroupSlug(upstreamGroup)

	// 1. Direct "default" group or matching Slug / Name.
	for i := range *localGroups {
		rg := &(*localGroups)[i]
		if strings.EqualFold(upstreamGroup, "default") && rg.Slug == "default" {
			return rg, false, nil
		}
		if strings.EqualFold(rg.Slug, upstreamGroup) || rg.Slug == normSlug || strings.EqualFold(rg.Name, upstreamGroup) {
			return rg, false, nil
		}
	}

	newGrp := &domain.RouteGroup{
		ID:                    domain.NewID("grp"),
		Slug:                  normSlug,
		Name:                  upstreamGroup,
		Description:           fmt.Sprintf("Synced from %s [%s]", upstreamName, upstreamGroup),
		RoutingStrategy:       domain.StrategyAutoCost,
		AllowCrossProtocol:    true,
		HedgeEnabled:          false,
		FirstContentTimeoutMs: 15000,
		MaxSwitches:           3,
		OutlierMaxEjectionPct: 10,
		StickyEnabled:         true,
		ModelAllowlist:        []string{},
		Bindings:              []domain.GroupUpstreamBinding{},
		KeyBindings:           []domain.GroupKeyBinding{},
		Enabled:               true,
		CreatedAt:             ts,
		UpdatedAt:             ts,
	}
	if err := s.store.CreateRouteGroup(ctx, newGrp); err != nil {
		return nil, false, err
	}
	*localGroups = append(*localGroups, *newGrp)
	return &(*localGroups)[len(*localGroups)-1], true, nil
}

func findLocalGroupByIDOrSlug(groups []domain.RouteGroup, idOrSlug string) *domain.RouteGroup {
	for i := range groups {
		if groups[i].ID == idOrSlug || groups[i].Slug == idOrSlug {
			return &groups[i]
		}
	}
	return nil
}

func mergeGroupID(existing []string, groupID string) []string {
	out := make([]string, 0, len(existing)+1)
	out = append(out, existing...)
	out = append(out, groupID)
	return dedupAndSortStrings(out)
}

func updateKeyInSlice(keys []domain.UpstreamKey, updated domain.UpstreamKey) {
	for i := range keys {
		if keys[i].ID == updated.ID {
			keys[i] = updated
			return
		}
	}
}
