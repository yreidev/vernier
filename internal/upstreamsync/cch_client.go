package upstreamsync

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/domain"

	"github.com/tidwall/gjson"
)

const (
	cchUserAgent  = "Mozilla/5.0 (compatible; Vernier/0.1)"
	cchSessionTTL = 10 * time.Minute
)

type cchSessionEntry struct {
	cookie    string
	expiresAt time.Time
}

type cchQuotaInfo struct {
	KeyIsEnabled      bool
	UserIsEnabled     bool
	KeyProviderGroup  string
	UserProviderGroup string
	ExpiresAt         string
	UserExpiresAt     string
	Currency          string
	Windows           []domain.BalanceWindow
	TotalUsedHint     *float64
	TightestScope     string
	TightestRemaining *float64
	TightestUsed      *float64
}

func (s *Service) cchCacheKey(baseURL, proxyURL, secret string) string {
	return normalizeSiteRoot(baseURL) + "|" + strings.TrimSpace(proxyURL) + "|" + sha256Hex(secret)
}

func (s *Service) getCachedCCHCookie(key string) string {
	s.balanceMu.Lock()
	defer s.balanceMu.Unlock()
	if s.cchSessions == nil {
		return ""
	}
	ent, ok := s.cchSessions[key]
	if !ok || ent == nil || !ent.expiresAt.After(s.now()) {
		delete(s.cchSessions, key)
		return ""
	}
	return ent.cookie
}

func (s *Service) setCachedCCHCookie(key, cookie string) {
	s.balanceMu.Lock()
	defer s.balanceMu.Unlock()
	if s.cchSessions == nil {
		s.cchSessions = make(map[string]*cchSessionEntry)
	}
	if cookie == "" {
		delete(s.cchSessions, key)
		return
	}
	s.cchSessions[key] = &cchSessionEntry{
		cookie:    cookie,
		expiresAt: s.now().Add(cchSessionTTL),
	}
}

func (s *Service) loginCCH(ctx context.Context, upstream *domain.Upstream, secret string) (string, error) {
	root := normalizeSiteRoot(upstream.BaseURL)
	if root == "" {
		return "", fmt.Errorf("%w: baseUrl is empty", ErrInvalidInput)
	}
	if strings.TrimSpace(secret) == "" {
		return "", fmt.Errorf("%w: CCH 余额探测需要密钥", ErrInvalidInput)
	}

	hdr := make(http.Header)
	for k, v := range upstream.ExtraHeaders {
		if strings.TrimSpace(k) != "" {
			hdr.Set(k, v)
		}
	}
	hdr.Set("Accept", "application/json")
	hdr.Set("Content-Type", "application/json")
	if hdr.Get("User-Agent") == "" {
		hdr.Set("User-Agent", cchUserAgent)
	}
	if hdr.Get("Origin") == "" {
		hdr.Set("Origin", root)
	}
	if hdr.Get("Referer") == "" {
		hdr.Set("Referer", root+"/login")
	}

	code, respHdr, body, err := s.doHTTPRequestWithHeaders(
		ctx,
		http.MethodPost,
		root+"/api/auth/login",
		upstream.ProxyURL,
		hdr,
		map[string]any{"key": secret},
		false,
		maxResponseBytes,
	)
	if err != nil {
		return "", fmt.Errorf("%s", redactSecret(err.Error(), secret))
	}

	// Extract auth-token from Set-Cookie headers.
	var authCookie string
	if len(respHdr) > 0 {
		dummyResp := &http.Response{Header: respHdr}
		for _, c := range dummyResp.Cookies() {
			if c.Name == "auth-token" && strings.TrimSpace(c.Value) != "" {
				authCookie = strings.TrimSpace(c.Value)
				break
			}
		}
	}
	if authCookie == "" && gjson.ValidBytes(body) {
		p := gjson.ParseBytes(body)
		for _, path := range []string{"token", "authToken", "data.token"} {
			if v := strings.TrimSpace(p.Get(path).String()); v != "" {
				authCookie = v
				break
			}
		}
	}

	if code != http.StatusOK || authCookie == "" {
		msg := redactSecret(extractUpstreamErrMsg(body), secret)
		return "", fmt.Errorf("%w: CCH login HTTP %d: %s", ErrUpstreamHTTP, code, msg)
	}

	s.setCachedCCHCookie(s.cchCacheKey(upstream.BaseURL, upstream.ProxyURL, secret), authCookie)
	return authCookie, nil
}

func (s *Service) callCCHMyUsage(
	ctx context.Context,
	upstream *domain.Upstream,
	secret string,
	actionPath string,
	payload any,
) (int, []byte, error) {
	root := normalizeSiteRoot(upstream.BaseURL)
	if root == "" {
		return 0, nil, fmt.Errorf("%w: baseUrl is empty", ErrInvalidInput)
	}
	cacheKey := s.cchCacheKey(upstream.BaseURL, upstream.ProxyURL, secret)
	cookie := s.getCachedCCHCookie(cacheKey)
	if cookie == "" {
		var err error
		cookie, err = s.loginCCH(ctx, upstream, secret)
		if err != nil {
			return 0, nil, err
		}
	}

	doCall := func(tok string) (int, []byte, error) {
		hdr := make(http.Header)
		for k, v := range upstream.ExtraHeaders {
			if strings.TrimSpace(k) != "" {
				hdr.Set(k, v)
			}
		}
		hdr.Set("Accept", "application/json")
		hdr.Set("Content-Type", "application/json")
		if hdr.Get("User-Agent") == "" {
			hdr.Set("User-Agent", cchUserAgent)
		}
		if hdr.Get("Origin") == "" {
			hdr.Set("Origin", root)
		}
		if hdr.Get("Referer") == "" {
			hdr.Set("Referer", root+"/my-usage")
		}
		hdr.Set("Cookie", "auth-token="+tok)
		if payload == nil {
			payload = map[string]any{}
		}
		code, _, body, err := s.doHTTPRequestWithHeaders(
			ctx,
			http.MethodPost,
			root+actionPath,
			upstream.ProxyURL,
			hdr,
			payload,
			false,
			maxResponseBytes,
		)
		if err != nil {
			return code, nil, fmt.Errorf("%s", redactSecret(err.Error(), secret))
		}
		return code, body, nil
	}

	code, body, err := doCall(cookie)
	if err == nil && (code == http.StatusUnauthorized || code == http.StatusForbidden) && !isHTMLResponse(body) {
		s.setCachedCCHCookie(cacheKey, "")
		fresh, loginErr := s.loginCCH(ctx, upstream, secret)
		if loginErr != nil {
			return code, body, loginErr
		}
		return doCall(fresh)
	}
	return code, body, err
}

func (s *Service) fetchCCHQuota(ctx context.Context, upstream *domain.Upstream, secret string) (*cchQuotaInfo, int, []byte, error) {
	code, body, err := s.callCCHMyUsage(ctx, upstream, secret, "/api/actions/my-usage/getMyQuota", map[string]any{})
	if err != nil {
		return nil, code, body, err
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return nil, code, body, fmt.Errorf("%w: CCH getMyQuota HTTP %d: %s", ErrUpstreamHTTP, code, redactSecret(extractUpstreamErrMsg(body), secret))
	}

	parsed := gjson.ParseBytes(body)
	if okRes := parsed.Get("ok"); okRes.Exists() && !okRes.Bool() {
		return nil, code, body, fmt.Errorf("%w: CCH getMyQuota rejected: %s", ErrUpstreamHTTP, redactSecret(extractUpstreamErrMsg(body), secret))
	}
	if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
		return nil, code, body, fmt.Errorf("%w: CCH getMyQuota failed: %s", ErrUpstreamHTTP, redactSecret(extractUpstreamErrMsg(body), secret))
	}
	obj := parsed
	if d := parsed.Get("data"); d.IsObject() && !parsed.Get("keyLimitTotalUsd").Exists() && !parsed.Get("userLimitTotalUsd").Exists() {
		obj = d
	}

	// Verify it looks like a CCH quota object.
	hasCCHField := false
	for _, probeField := range []string{
		"keyLimit5hUsd", "keyLimitDailyUsd", "keyLimitWeeklyUsd", "keyLimitMonthlyUsd", "keyLimitTotalUsd",
		"userLimit5hUsd", "userLimitDailyUsd", "userLimitWeeklyUsd", "userLimitMonthlyUsd", "userLimitTotalUsd",
		"keyCurrentTotalUsd", "userCurrentTotalUsd", "keyIsEnabled", "userIsEnabled",
	} {
		if obj.Get(probeField).Exists() {
			hasCCHField = true
			break
		}
	}
	if !hasCCHField {
		return nil, code, body, fmt.Errorf("%w: CCH getMyQuota 响应不含标准配额字段", ErrUpstreamHTTP)
	}

	info := &cchQuotaInfo{
		KeyIsEnabled:      !obj.Get("keyIsEnabled").Exists() || obj.Get("keyIsEnabled").Bool(),
		UserIsEnabled:     !obj.Get("userIsEnabled").Exists() || obj.Get("userIsEnabled").Bool(),
		KeyProviderGroup:  strings.TrimSpace(obj.Get("keyProviderGroup").String()),
		UserProviderGroup: strings.TrimSpace(obj.Get("userProviderGroup").String()),
		ExpiresAt:         strings.TrimSpace(obj.Get("expiresAt").String()),
		UserExpiresAt:     strings.TrimSpace(obj.Get("userExpiresAt").String()),
		Currency:          strings.ToUpper(strings.TrimSpace(obj.Get("currencyCode").String())),
	}
	if info.Currency == "" {
		info.Currency = "USD"
	}

	type windowSpec struct {
		name     string
		scope    string
		limitKey string
		usedKey  string
		primary  bool
	}
	specs := []windowSpec{
		{name: "key:5h", scope: "key", limitKey: "keyLimit5hUsd", usedKey: "keyCurrent5hUsd"},
		{name: "key:daily", scope: "key", limitKey: "keyLimitDailyUsd", usedKey: "keyCurrentDailyUsd"},
		{name: "key:weekly", scope: "key", limitKey: "keyLimitWeeklyUsd", usedKey: "keyCurrentWeeklyUsd"},
		{name: "key:monthly", scope: "key", limitKey: "keyLimitMonthlyUsd", usedKey: "keyCurrentMonthlyUsd"},
		{name: "key:total", scope: "key", limitKey: "keyLimitTotalUsd", usedKey: "keyCurrentTotalUsd", primary: true},
		{name: "user:5h", scope: "account", limitKey: "userLimit5hUsd", usedKey: "userCurrent5hUsd"},
		{name: "user:daily", scope: "account", limitKey: "userLimitDailyUsd", usedKey: "userCurrentDailyUsd"},
		{name: "user:weekly", scope: "account", limitKey: "userLimitWeeklyUsd", usedKey: "userCurrentWeeklyUsd"},
		{name: "user:monthly", scope: "account", limitKey: "userLimitMonthlyUsd", usedKey: "userCurrentMonthlyUsd"},
		{name: "user:total", scope: "account", limitKey: "userLimitTotalUsd", usedKey: "userCurrentTotalUsd", primary: true},
	}

	for _, sp := range specs {
		lim := parseOptionalFloat(obj.Get(sp.limitKey))
		if lim == nil || *lim <= 0 {
			continue
		}
		used := 0.0
		if uVal := parseOptionalFloat(obj.Get(sp.usedKey)); uVal != nil {
			used = *uVal
		}
		rem := *lim - used
		win := domain.BalanceWindow{
			Name:      sp.name,
			Used:      used,
			Limit:     *lim,
			Remaining: rem,
			Unit:      info.Currency,
		}
		info.Windows = append(info.Windows, win)
		if info.TightestRemaining == nil || rem < *info.TightestRemaining {
			rCopy := rem
			uCopy := used
			info.TightestRemaining = &rCopy
			info.TightestUsed = &uCopy
			info.TightestScope = sp.scope
		}
	}

	if u := parseOptionalFloat(obj.Get("keyCurrentTotalUsd")); u != nil && *u >= 0 {
		info.TotalUsedHint = u
	} else if u := parseOptionalFloat(obj.Get("userCurrentTotalUsd")); u != nil && *u >= 0 {
		info.TotalUsedHint = u
	}
	if info.TightestScope == "" {
		info.TightestScope = "account"
	}

	return info, code, body, nil
}

func (s *Service) probeCCHBalance(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, lowThreshold float64) (*domain.BalanceSnapshot, bool) {
	now := s.now()
	info, _, _, err := s.fetchCCHQuota(ctx, upstream, key.SecretPlain)
	if err != nil {
		if upstream.UpstreamType == domain.UpstreamTypeCCH {
			return &domain.BalanceSnapshot{
				Status:    domain.BalanceStatusError,
				Source:    "cch",
				Scope:     "account",
				Error:     truncateStr(err.Error(), 220),
				CheckedAt: &now,
			}, true
		}
		return nil, false
	}

	snap := &domain.BalanceSnapshot{
		Source:        "cch",
		Scope:         info.TightestScope,
		Currency:      info.Currency,
		Windows:       info.Windows,
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}

	var notes []string
	if info.KeyProviderGroup != "" {
		notes = append(notes, "分组: "+info.KeyProviderGroup)
	}
	if !info.KeyIsEnabled || !info.UserIsEnabled {
		notes = append(notes, "CCH 密钥或账户已禁用")
	}
	if exp := earliestExpiryNote(info.ExpiresAt, info.UserExpiresAt); exp != "" {
		notes = append(notes, "到期: "+exp)
	}

	if info.TightestRemaining != nil {
		amt := *info.TightestRemaining
		snap.Amount = &amt
		snap.Used = info.TightestUsed
		snap.Status = classifyAmountStatus(amt, lowThreshold)
	} else {
		snap.Unlimited = true
		snap.Status = domain.BalanceStatusUnlimited
		snap.Used = info.TotalUsedHint
	}
	if !info.KeyIsEnabled || !info.UserIsEnabled {
		snap.Status = domain.BalanceStatusError
		snap.Error = "CCH 密钥或账户已禁用"
	}
	if len(notes) > 0 {
		snap.Note = strings.Join(notes, " · ")
	}
	return snap, true
}

func (s *Service) tryProbeCCH(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey) (*KeyRatioSyncResult, bool) {
	if key == nil || strings.TrimSpace(key.SecretPlain) == "" {
		return &KeyRatioSyncResult{
			KeyID:   "",
			Status:  StatusUnsupported,
			Source:  "cch",
			Message: "CCH 探测需要先配置上游密钥",
		}, false
	}

	quota, _, _, err := s.fetchCCHQuota(ctx, upstream, key.SecretPlain)
	if err != nil {
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "cch",
			Message: err.Error(),
		}, false
	}

	groupName := strings.TrimSpace(quota.KeyProviderGroup)
	if groupName == "" {
		groupName = strings.TrimSpace(quota.UserProviderGroup)
	}

	code, body, logErr := s.callCCHMyUsage(ctx, upstream, key.SecretPlain, "/api/actions/my-usage/getMyUsageLogsBatchFull", map[string]any{"limit": 100})
	if logErr == nil && code == http.StatusOK && gjson.ValidBytes(body) {
		weightedMult := computeCCHWeightedMultiplier(body, s.now().Add(-24*time.Hour))
		if weightedMult > 0 {
			updatedKey, uErr := s.store.UpdateUpstreamKeyRatio(ctx, key.ID, weightedMult, groupName, "cch", s.now())
			if uErr != nil {
				return &KeyRatioSyncResult{
					KeyID:   key.ID,
					Status:  StatusUnsupported,
					Source:  "cch",
					Message: uErr.Error(),
				}, true
			}
			mCopy := weightedMult
			return &KeyRatioSyncResult{
				KeyID:         key.ID,
				Status:        StatusSynced,
				Source:        "cch",
				Multiplier:    &mCopy,
				UpstreamGroup: groupName,
				Message:       fmt.Sprintf("已从 CCH 近 24 小时用量日志同步有效倍率 %.4g", weightedMult),
				UpdatedKey:    updatedKey,
			}, true
		}
	}

	return &KeyRatioSyncResult{
		KeyID:         key.ID,
		Status:        StatusUnsupported,
		Source:        "cch",
		UpstreamGroup: groupName,
		Message:       "CCH 接口已识别，但近 24 小时无有效计费日志可推导倍率，请发起一次请求后再探测或手动配置",
	}, true
}

func computeCCHWeightedMultiplier(body []byte, cutoff time.Time) float64 {
	parsed := gjson.ParseBytes(body)
	var logs gjson.Result
	switch {
	case parsed.Get("logs").IsArray():
		logs = parsed.Get("logs")
	case parsed.Get("data.logs").IsArray():
		logs = parsed.Get("data.logs")
	case parsed.Get("data").IsArray():
		logs = parsed.Get("data")
	case parsed.IsArray():
		logs = parsed
	}
	if !logs.IsArray() {
		return 0
	}

	var weightedSum, totalCost float64
	logs.ForEach(func(_, item gjson.Result) bool {
		if sc := item.Get("statusCode"); sc.Exists() && sc.Int() >= 400 {
			return true
		}
		if blocked := strings.TrimSpace(item.Get("blockedBy").String()); blocked != "" {
			return true
		}
		if tsRaw := strings.TrimSpace(item.Get("createdAt").String()); tsRaw != "" {
			if ts, err := parseFlexibleTime(tsRaw); err == nil && ts.Before(cutoff) {
				return true
			}
		}
		cost := item.Get("costUsd").Float()
		if cost <= 0 {
			cost = item.Get("cost").Float()
		}
		if cost <= 0 {
			return true
		}

		var mult float64
		for _, field := range []string{"costMultiplier", "providerMultiplier", "multiplier"} {
			if v := item.Get(field).Float(); v > 0 {
				mult = v
				break
			}
		}
		if mult <= 0 {
			if chain := item.Get("providerChain"); chain.IsArray() {
				chain.ForEach(func(_, node gjson.Result) bool {
					if nodeErr := strings.TrimSpace(node.Get("errorMessage").String()); nodeErr != "" {
						return true
					}
					for _, field := range []string{"costMultiplier", "multiplier", "providerMultiplier"} {
						if v := node.Get(field).Float(); v > 0 {
							mult = v
						}
					}
					return true
				})
			}
		}
		if mult > 0 {
			weightedSum += cost * mult
			totalCost += cost
		}
		return true
	})

	if totalCost <= 0 || weightedSum <= 0 {
		return 0
	}
	// Round to 6 decimal places to keep float output tidy.
	return math.Round((weightedSum/totalCost)*1e6) / 1e6
}

func parseOptionalFloat(res gjson.Result) *float64 {
	if !res.Exists() || res.Type == gjson.Null {
		return nil
	}
	switch res.Type {
	case gjson.Number:
		v := res.Float()
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		return &v
	case gjson.String:
		s := strings.TrimSpace(res.String())
		if s == "" {
			return nil
		}
		if v, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return &v
		}
	}
	return nil
}

func parseFlexibleTime(raw string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp %q", raw)
}

func earliestExpiryNote(candidates ...string) string {
	for _, raw := range candidates {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if ts, err := parseFlexibleTime(raw); err == nil {
			taipei := time.FixedZone("Asia/Taipei", 8*3600)
			return ts.In(taipei).Format("2006-01-02 15:04")
		}
		return raw
	}
	return ""
}

func isHTMLResponse(body []byte) bool {
	trimmed := strings.ToLower(strings.TrimSpace(string(body)))
	return strings.HasPrefix(trimmed, "<!doctype html") || strings.HasPrefix(trimmed, "<html")
}
