package upstreamsync

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/domain"

	"github.com/tidwall/gjson"
)

const customBalanceMaxBytes = 256 << 10 // 256 KiB

var unsupportedOfficialHosts = map[string]struct{}{
	"api.openai.com":                    {},
	"api.anthropic.com":                 {},
	"generativelanguage.googleapis.com": {},
	"aiplatform.googleapis.com":         {},
	"dashscope.aliyuncs.com":            {},
	"api.hunyuan.cloud.tencent.com":     {},
	"qianfan.baidubce.com":              {},
	"api.stepfun.com":                   {},
	"api.groq.com":                      {},
	"api.mistral.ai":                    {},
	"api.cohere.com":                    {},
	"api.cohere.ai":                     {},
	"api.perplexity.ai":                 {},
	"api.together.xyz":                  {},
	"api.fireworks.ai":                  {},
	"api.cerebras.ai":                   {},
	"integrate.api.nvidia.com":          {},
}

func knownUnsupportedBalanceHost(rawBaseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawBaseURL))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if _, ok := unsupportedOfficialHosts[host]; ok {
		return true
	}
	if strings.HasPrefix(host, "ark.") && strings.HasSuffix(host, ".volces.com") {
		return true
	}
	if strings.HasPrefix(host, "bedrock-runtime.") && strings.HasSuffix(host, ".amazonaws.com") {
		return true
	}
	return false
}

func extractHostname(rawBaseURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawBaseURL))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func redactSecret(text, secret string) string {
	if text == "" || strings.TrimSpace(secret) == "" {
		return text
	}
	text = strings.ReplaceAll(text, secret, "***")
	if escaped := url.QueryEscape(secret); escaped != secret {
		text = strings.ReplaceAll(text, escaped, "***")
	}
	if bare := stripSKPrefix(secret); len(bare) >= 8 && bare != secret {
		text = strings.ReplaceAll(text, bare, "***")
	}
	return text
}

func (s *Service) probeCustomBalance(ctx context.Context, upstream *domain.Upstream, secret string, cfg *domain.CustomBalanceConfig, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	root := normalizeSiteRoot(upstream.BaseURL)
	expand := func(raw string, urlEscapeSecret bool) string {
		sVal := secret
		if urlEscapeSecret {
			sVal = url.QueryEscape(secret)
		}
		out := strings.ReplaceAll(raw, "{{apiKey}}", sVal)
		out = strings.ReplaceAll(out, "{{baseUrl}}", root)
		return out
	}

	rawURL := strings.TrimSpace(expand(cfg.URL, true))
	if rawURL == "" {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "custom",
			Error:     "自定义余额查询 URL 不能为空",
			CheckedAt: &now,
		}
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "custom",
			Error:     "自定义余额查询 URL 格式无效，仅支持 http/https",
			CheckedAt: &now,
		}
	}

	method := strings.ToUpper(strings.TrimSpace(cfg.Method))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "custom",
			Error:     fmt.Sprintf("不支持的自定义请求方法 %s，仅支持 GET 或 POST", method),
			CheckedAt: &now,
		}
	}

	hdr := make(http.Header)
	for k, v := range upstream.ExtraHeaders {
		if strings.TrimSpace(k) != "" {
			hdr.Set(k, v)
		}
	}
	usesSecret := strings.Contains(cfg.URL, "{{apiKey}}") || strings.Contains(cfg.Body, "{{apiKey}}")
	for k, v := range cfg.Headers {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if strings.Contains(v, "{{apiKey}}") {
			usesSecret = true
		}
		hdr.Set(k, expand(v, false))
	}
	if hdr.Get("Accept") == "" {
		hdr.Set("Accept", "application/json")
	}

	var reqBody any
	if method == http.MethodPost && strings.TrimSpace(cfg.Body) != "" {
		reqBody = expand(cfg.Body, false)
	}

	scope := "account"
	if usesSecret {
		scope = "key"
	}

	code, _, body, err := s.doHTTPRequestWithHeaders(ctx, method, rawURL, upstream.ProxyURL, hdr, reqBody, true, customBalanceMaxBytes)
	if err != nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "custom",
			Scope:     scope,
			Error:     truncateStr(redactSecret(err.Error(), secret), 220),
			CheckedAt: &now,
		}
	}
	if code < 200 || code >= 300 {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "custom",
			Scope:     scope,
			Error:     truncateStr(fmt.Sprintf("HTTP %d: %s", code, redactSecret(extractUpstreamErrMsg(body), secret)), 220),
			CheckedAt: &now,
		}
	}
	if !gjson.ValidBytes(body) {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "custom",
			Scope:     scope,
			Error:     "自定义接口返回非 JSON 响应",
			CheckedAt: &now,
		}
	}

	divisor := cfg.Divisor
	if divisor <= 0 {
		divisor = 1
	}
	currency := strings.ToUpper(strings.TrimSpace(cfg.Currency))
	if currency == "" {
		currency = "USD"
	}

	parsed := gjson.ParseBytes(body)
	var amt *float64
	var usedPtr *float64

	if strings.TrimSpace(cfg.UsedJSONPath) != "" {
		if u := parseOptionalFloat(parsed.Get(strings.TrimSpace(cfg.UsedJSONPath))); u != nil {
			v := *u / divisor
			usedPtr = &v
		}
	}

	if path := strings.TrimSpace(cfg.JSONPath); path != "" {
		val := parseOptionalFloat(parsed.Get(path))
		if val == nil {
			return &domain.BalanceSnapshot{
				Status:    domain.BalanceStatusError,
				Source:    "custom",
				Scope:     scope,
				Error:     fmt.Sprintf("JSONPath %q 未匹配到数值", path),
				CheckedAt: &now,
			}
		}
		v := *val / divisor
		amt = &v
	} else if limPath := strings.TrimSpace(cfg.LimitJSONPath); limPath != "" {
		limVal := parseOptionalFloat(parsed.Get(limPath))
		if limVal == nil {
			return &domain.BalanceSnapshot{
				Status:    domain.BalanceStatusError,
				Source:    "custom",
				Scope:     scope,
				Error:     fmt.Sprintf("LimitJSONPath %q 未匹配到数值", limPath),
				CheckedAt: &now,
			}
		}
		limScaled := *limVal / divisor
		usedScaled := 0.0
		if usedPtr != nil {
			usedScaled = *usedPtr
		}
		rem := limScaled - usedScaled
		amt = &rem
	} else {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "custom",
			Scope:     scope,
			Error:     "自定义余额探测未配置 jsonPath 或 limitJsonPath",
			CheckedAt: &now,
		}
	}

	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(*amt, lowThreshold),
		Source:        "custom",
		Scope:         scope,
		Amount:        amt,
		Used:          usedPtr,
		Currency:      currency,
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

// probeKnownVendorBalance dispatches direct vendor balance APIs recognized by hostname.
func (s *Service) probeKnownVendorBalance(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, lowThreshold float64) (*domain.BalanceSnapshot, bool) {
	host := extractHostname(upstream.BaseURL)
	if host == "" {
		return nil, false
	}
	switch {
	case host == "api.deepseek.com" || strings.HasSuffix(host, ".deepseek.com"):
		return s.probeDeepSeekBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai"):
		return s.probeOpenRouterBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "siliconflow"):
		return s.probeSiliconFlowBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "moonshot"):
		return s.probeMoonshotBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "minimax"):
		return s.probeMiniMaxBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case host == "open.bigmodel.cn" || host == "api.z.ai" || strings.Contains(host, "bigmodel.cn"):
		return s.probeZhipuBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case host == "api.x.ai" || strings.HasSuffix(host, ".x.ai"):
		return s.probeXAIBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "novita.ai"):
		return s.probeNovitaBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "302.ai") || strings.Contains(host, "302ai"):
		return s.probe302AIBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "aiproxy"):
		return s.probeAIProxyBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "openai-sb"):
		return s.probeOpenAISBBalance(ctx, upstream, key.SecretPlain, lowThreshold), true
	case strings.Contains(host, "api2gpt") || strings.Contains(host, "aigc2d") || strings.Contains(host, "closeai"):
		return s.probeCreditGrantsBalance(ctx, upstream, key.SecretPlain, "credit_grants", lowThreshold), true
	default:
		return nil, false
	}
}

func (s *Service) vendorErrSnap(source, scope, secret string, code int, body []byte, err error) *domain.BalanceSnapshot {
	now := s.now()
	var msg string
	if err != nil {
		msg = redactSecret(err.Error(), secret)
	} else {
		msg = fmt.Sprintf("HTTP %d: %s", code, redactSecret(extractUpstreamErrMsg(body), secret))
	}
	return &domain.BalanceSnapshot{
		Status:    domain.BalanceStatusError,
		Source:    source,
		Scope:     scope,
		Error:     truncateStr(msg, 220),
		CheckedAt: &now,
	}
}

func (s *Service) probeDeepSeekBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/user/balance", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("deepseek", "account", secret, code, body, err)
	}
	p := gjson.ParseBytes(body)
	infos := p.Get("balance_infos")
	if !infos.IsArray() || len(infos.Array()) == 0 {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "deepseek",
			Scope:     "account",
			Error:     "DeepSeek 未返回 balance_infos 余额字段",
			CheckedAt: &now,
		}
	}
	var chosen gjson.Result
	for _, entry := range infos.Array() {
		if !chosen.Exists() {
			chosen = entry
		}
		if strings.EqualFold(entry.Get("currency").String(), "CNY") {
			chosen = entry
			break
		}
	}
	balPtr := parseOptionalFloat(chosen.Get("total_balance"))
	if balPtr == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "deepseek",
			Scope:     "account",
			Error:     "DeepSeek total_balance 解析失败",
			CheckedAt: &now,
		}
	}
	currency := strings.ToUpper(strings.TrimSpace(chosen.Get("currency").String()))
	if currency == "" {
		currency = "CNY"
	}
	var notes []string
	if g := parseOptionalFloat(chosen.Get("granted_balance")); g != nil && *g > 0 {
		notes = append(notes, fmt.Sprintf("赠送 %.2f", *g))
	}
	if t := parseOptionalFloat(chosen.Get("topped_up_balance")); t != nil && *t > 0 {
		notes = append(notes, fmt.Sprintf("充值 %.2f", *t))
	}
	amt := *balPtr
	status := classifyAmountStatus(amt, lowThreshold)
	if p.Get("is_available").Exists() && !p.Get("is_available").Bool() && amt <= 0 {
		status = domain.BalanceStatusEmpty
	}
	return &domain.BalanceSnapshot{
		Status:        status,
		Source:        "deepseek",
		Scope:         "account",
		Amount:        &amt,
		Currency:      currency,
		Note:          strings.Join(notes, " · "),
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeOpenRouterBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/v1/key", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("openrouter", "key", secret, code, body, err)
	}
	data := gjson.ParseBytes(body).Get("data")
	usage := data.Get("usage").Float()
	if rem := parseOptionalFloat(data.Get("limit_remaining")); rem != nil {
		amt := *rem
		var windows []domain.BalanceWindow
		if lim := parseOptionalFloat(data.Get("limit")); lim != nil && *lim > 0 {
			windows = append(windows, domain.BalanceWindow{
				Name:      "key:limit",
				Used:      usage,
				Limit:     *lim,
				Remaining: amt,
				Unit:      "USD",
			})
		}
		note := ""
		if data.Get("is_free_tier").Bool() {
			note = "免费层级"
		}
		return &domain.BalanceSnapshot{
			Status:        classifyAmountStatus(amt, lowThreshold),
			Source:        "openrouter",
			Scope:         "key",
			Amount:        &amt,
			Used:          &usage,
			Currency:      "USD",
			Windows:       windows,
			Note:          note,
			CheckedAt:     &now,
			LastSuccessAt: &now,
		}
	}

	// Key has no cap -> try /api/v1/credits for account balance.
	cCode, cBody, cErr := s.doJSONRequest(ctx, http.MethodGet, root+"/api/v1/credits", upstream.ProxyURL, hdr, nil)
	if cErr == nil && (cCode == http.StatusForbidden || cCode == http.StatusUnauthorized) {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "openrouter",
			Scope:     "account",
			Used:      &usage,
			Currency:  "USD",
			Note:      "该密钥无额度上限，查询账户总余额需要 Management Key",
			CheckedAt: &now,
		}
	}
	if cErr != nil || cCode != http.StatusOK || !gjson.ValidBytes(cBody) {
		return s.vendorErrSnap("openrouter", "account", secret, cCode, cBody, cErr)
	}
	cData := gjson.ParseBytes(cBody).Get("data")
	totalCredits := cData.Get("total_credits").Float()
	totalUsage := cData.Get("total_usage").Float()
	amt := totalCredits - totalUsage
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "openrouter",
		Scope:         "account",
		Amount:        &amt,
		Used:          &totalUsage,
		Currency:      "USD",
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeSiliconFlowBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	currency := "CNY"
	if strings.Contains(strings.ToLower(root), "siliconflow.com") {
		currency = "USD"
	}
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/user/info", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		if err == nil && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) {
			return &domain.BalanceSnapshot{
				Status:    domain.BalanceStatusUnsupported,
				Source:    "siliconflow",
				Scope:     "account",
				Currency:  currency,
				Note:      "SiliconFlow 已下线该密钥的 /v1/user/info 余额接口",
				CheckedAt: &now,
			}
		}
		return s.vendorErrSnap("siliconflow", "account", secret, code, body, err)
	}
	p := gjson.ParseBytes(body)
	if p.Get("code").Int() != 20000 {
		return s.vendorErrSnap("siliconflow", "account", secret, code, body, nil)
	}
	bal := parseOptionalFloat(p.Get("data.totalBalance"))
	if bal == nil {
		bal = parseOptionalFloat(p.Get("data.balance"))
	}
	if bal == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "siliconflow",
			Scope:     "account",
			Error:     "SiliconFlow 响应缺少 totalBalance 字段",
			CheckedAt: &now,
		}
	}
	var notes []string
	if gift := parseOptionalFloat(p.Get("data.balance")); gift != nil && *gift > 0 {
		notes = append(notes, fmt.Sprintf("赠送 %.2f", *gift))
	}
	if chg := parseOptionalFloat(p.Get("data.chargeBalance")); chg != nil && *chg > 0 {
		notes = append(notes, fmt.Sprintf("充值 %.2f", *chg))
	}
	amt := *bal
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "siliconflow",
		Scope:         "account",
		Amount:        &amt,
		Currency:      currency,
		Note:          strings.Join(notes, " · "),
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeMoonshotBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	currency := "CNY"
	if strings.Contains(strings.ToLower(root), "moonshot.ai") {
		currency = "USD"
	}
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/users/me/balance", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("moonshot", "account", secret, code, body, err)
	}
	p := gjson.ParseBytes(body)
	if !p.Get("status").Bool() || p.Get("code").Int() != 0 {
		return s.vendorErrSnap("moonshot", "account", secret, code, body, nil)
	}
	bal := parseOptionalFloat(p.Get("data.available_balance"))
	if bal == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "moonshot",
			Scope:     "account",
			Error:     "Moonshot 响应缺少 available_balance 字段",
			CheckedAt: &now,
		}
	}
	var notes []string
	if cash := parseOptionalFloat(p.Get("data.cash_balance")); cash != nil {
		notes = append(notes, fmt.Sprintf("现金 %.2f", *cash))
	}
	if voucher := parseOptionalFloat(p.Get("data.voucher_balance")); voucher != nil && *voucher > 0 {
		notes = append(notes, fmt.Sprintf("代金券 %.2f", *voucher))
	}
	amt := *bal
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "moonshot",
		Scope:         "account",
		Amount:        &amt,
		Currency:      currency,
		Note:          strings.Join(notes, " · "),
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeMiniMaxBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/token_plan/remains", upstream.ProxyURL, hdr, nil)
	if err != nil {
		return s.vendorErrSnap("minimax", "account", secret, code, body, err)
	}
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "minimax",
			Scope:     "account",
			Note:      "仅 MiniMax Token Plan 套餐密钥提供余量查询",
			CheckedAt: &now,
		}
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("minimax", "account", secret, code, body, nil)
	}
	p := gjson.ParseBytes(body)
	if sc := p.Get("base_resp.status_code").Int(); sc != 0 {
		return s.vendorErrSnap("minimax", "account", secret, code, body, nil)
	}
	tot := parseOptionalFloat(p.Get("data.current_interval_total_count"))
	used := parseOptionalFloat(p.Get("data.current_interval_usage_count"))
	if tot == nil || used == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "minimax",
			Scope:     "account",
			Note:      "仅 MiniMax Token Plan 套餐密钥提供余量查询",
			CheckedAt: &now,
		}
	}
	rem := *tot - *used
	var resetPtr *int64
	if r := p.Get("data.current_interval_reset_time").Int(); r > 0 {
		resetPtr = &r
	}
	return &domain.BalanceSnapshot{
		Status:   classifyAmountStatus(rem, lowThreshold),
		Source:   "minimax",
		Scope:    "account",
		Amount:   &rem,
		Used:     used,
		Currency: "TOKENS",
		Windows: []domain.BalanceWindow{{
			Name:      "interval",
			Used:      *used,
			Limit:     *tot,
			Remaining: rem,
			Unit:      "TOKENS",
			ResetAt:   resetPtr,
		}},
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeZhipuBalance(ctx context.Context, upstream *domain.Upstream, secret string, _ float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := make(http.Header)
	for k, v := range upstream.ExtraHeaders {
		if strings.TrimSpace(k) != "" {
			hdr.Set(k, v)
		}
	}
	hdr.Set("Accept", "application/json")
	hdr.Set("Content-Type", "application/json")
	// Zhipu monitor quota endpoint requires raw API key in Authorization header.
	hdr.Set("Authorization", strings.TrimSpace(secret))

	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/monitor/usage/quota/limit", upstream.ProxyURL, hdr, nil)
	if err != nil {
		return s.vendorErrSnap("zhipu", "account", secret, code, body, err)
	}
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "zhipu",
			Scope:     "account",
			Note:      "仅智谱 Coding Plan 密钥提供配额百分比查询",
			CheckedAt: &now,
		}
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("zhipu", "account", secret, code, body, nil)
	}
	p := gjson.ParseBytes(body)
	if !p.Get("success").Bool() {
		return s.vendorErrSnap("zhipu", "account", secret, code, body, nil)
	}
	plan := strings.TrimSpace(p.Get("data.level").String())
	var windows []domain.BalanceWindow
	var tokensRemaining *float64
	p.Get("data.limits").ForEach(func(_, item gjson.Result) bool {
		t := strings.TrimSpace(item.Get("type").String())
		pct := parseOptionalFloat(item.Get("percentage"))
		if pct == nil {
			return true
		}
		rem := 100.0 - *pct
		var resetPtr *int64
		if rt := item.Get("nextResetTime").Int(); rt > 0 {
			resetPtr = &rt
		}
		windows = append(windows, domain.BalanceWindow{
			Name:      strings.ToLower(t),
			Used:      *pct,
			Limit:     100,
			Remaining: rem,
			Unit:      "PCT",
			ResetAt:   resetPtr,
		})
		if t == "TOKENS_LIMIT" || tokensRemaining == nil {
			r := rem
			tokensRemaining = &r
		}
		return true
	})
	if tokensRemaining == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "zhipu",
			Scope:     "account",
			PlanName:  plan,
			Note:      "仅智谱 Coding Plan 密钥提供配额百分比查询",
			CheckedAt: &now,
		}
	}
	status := domain.BalanceStatusOK
	if *tokensRemaining <= 0 {
		status = domain.BalanceStatusEmpty
	} else if *tokensRemaining <= 10 {
		status = domain.BalanceStatusLow
	}
	return &domain.BalanceSnapshot{
		Status:        status,
		Source:        "zhipu",
		Scope:         "account",
		Amount:        tokensRemaining,
		Currency:      "PCT",
		PlanName:      plan,
		Windows:       windows,
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeXAIBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/api-key", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("xai", "key", secret, code, body, err)
	}
	p := gjson.ParseBytes(body)
	rem := parseOptionalFloat(p.Get("remaining_balance"))
	spent := parseOptionalFloat(p.Get("spent_balance"))
	if rem == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "xai",
			Scope:     "key",
			Currency:  "USD",
			Note:      "xAI 该密钥未开放余额字段",
			CheckedAt: &now,
		}
	}
	amt := *rem
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "xai",
		Scope:         "key",
		Amount:        &amt,
		Used:          spent,
		Currency:      "USD",
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeNovitaBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/user/balance", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("novita", "account", secret, code, body, err)
	}
	p := gjson.ParseBytes(body)
	raw := parseOptionalFloat(p.Get("credit_balance"))
	if raw == nil {
		raw = parseOptionalFloat(p.Get("data.credit_balance"))
	}
	if raw == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "novita",
			Scope:     "account",
			Error:     "Novita AI 响应缺少 credit_balance",
			CheckedAt: &now,
		}
	}
	amt := *raw / 10000.0
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "novita",
		Scope:         "account",
		Amount:        &amt,
		Currency:      "USD",
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probe302AIBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/302/user/info", upstream.ProxyURL, hdr, nil)
	if err == nil && code == http.StatusOK && gjson.ValidBytes(body) {
		p := gjson.ParseBytes(body)
		for _, path := range []string{"data.balance", "balance", "data.usd", "usd"} {
			if bal := parseOptionalFloat(p.Get(path)); bal != nil {
				amt := *bal
				return &domain.BalanceSnapshot{
					Status:        classifyAmountStatus(amt, lowThreshold),
					Source:        "302ai",
					Scope:         "account",
					Amount:        &amt,
					Currency:      "USD",
					CheckedAt:     &now,
					LastSuccessAt: &now,
				}
			}
		}
	}
	if snap := s.probeCreditGrantsBalance(ctx, upstream, secret, "302ai", lowThreshold); snap != nil && snap.Status != domain.BalanceStatusError {
		return snap
	}
	return s.vendorErrSnap("302ai", "account", secret, code, body, err)
}

func (s *Service) probeAIProxyBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := make(http.Header)
	for k, v := range upstream.ExtraHeaders {
		if strings.TrimSpace(k) != "" {
			hdr.Set(k, v)
		}
	}
	hdr.Set("Accept", "application/json")
	hdr.Set("Api-Key", strings.TrimSpace(secret))
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/report/getUserOverview", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		return s.vendorErrSnap("aiproxy", "account", secret, code, body, err)
	}
	p := gjson.ParseBytes(body)
	if !p.Get("success").Bool() {
		return s.vendorErrSnap("aiproxy", "account", secret, code, body, nil)
	}
	pts := parseOptionalFloat(p.Get("data.totalPoints"))
	if pts == nil {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    "aiproxy",
			Scope:     "account",
			Error:     "AIProxy 响应缺少 totalPoints",
			CheckedAt: &now,
		}
	}
	amt := *pts
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "aiproxy",
		Scope:         "account",
		Amount:        &amt,
		Currency:      "PTS",
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
}

func (s *Service) probeOpenAISBBalance(ctx context.Context, upstream *domain.Upstream, secret string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	for _, endpoint := range []string{"/sb-api/user/status", "/sb-api/user/credit"} {
		target := root + endpoint + "?api_key=" + url.QueryEscape(strings.TrimSpace(secret))
		code, body, err := s.doJSONRequest(ctx, http.MethodGet, target, upstream.ProxyURL, hdr, nil)
		if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
			continue
		}
		p := gjson.ParseBytes(body)
		for _, path := range []string{"data.credit", "credit", "data.balance", "balance"} {
			if val := parseOptionalFloat(p.Get(path)); val != nil {
				amt := *val
				return &domain.BalanceSnapshot{
					Status:        classifyAmountStatus(amt, lowThreshold),
					Source:        "openai_sb",
					Scope:         "account",
					Amount:        &amt,
					Currency:      "PTS",
					CheckedAt:     &now,
					LastSuccessAt: &now,
				}
			}
		}
	}
	return &domain.BalanceSnapshot{
		Status:    domain.BalanceStatusError,
		Source:    "openai_sb",
		Scope:     "account",
		Error:     "OpenAI-SB 余额查询失败",
		CheckedAt: &now,
	}
}

func (s *Service) probeCreditGrantsBalance(ctx context.Context, upstream *domain.Upstream, secret, source string, lowThreshold float64) *domain.BalanceSnapshot {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	hdr := buildKeyProbeHeaders(upstream, secret)
	if source == "" {
		source = "credit_grants"
	}
	var lastCode int
	var lastBody []byte
	var lastErr error
	for _, path := range []string{"/v1/dashboard/billing/credit_grants", "/dashboard/billing/credit_grants"} {
		code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+path, upstream.ProxyURL, hdr, nil)
		lastCode, lastBody, lastErr = code, body, err
		if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
			continue
		}
		p := gjson.ParseBytes(body)
		// Guard against HTML/unwrapped or New-API /api/usage/token style mismatch; credit_grants returns USD directly.
		rem := parseOptionalFloat(p.Get("total_remaining"))
		if rem == nil {
			rem = parseOptionalFloat(p.Get("total_available"))
		}
		if rem == nil {
			rem = parseOptionalFloat(p.Get("data.total_remaining"))
		}
		if rem == nil {
			continue
		}
		used := parseOptionalFloat(p.Get("total_used"))
		amt := *rem
		return &domain.BalanceSnapshot{
			Status:        classifyAmountStatus(amt, lowThreshold),
			Source:        source,
			Scope:         "key",
			Amount:        &amt,
			Used:          used,
			Currency:      "USD",
			CheckedAt:     &now,
			LastSuccessAt: &now,
		}
	}
	return s.vendorErrSnap(source, "key", secret, lastCode, lastBody, lastErr)
}

// formatUnixDateNote formats a Unix second timestamp for compact display notes.
func formatUnixDateNote(unixSec int64) string {
	if unixSec <= 0 {
		return ""
	}
	taipei := time.FixedZone("Asia/Taipei", 8*3600)
	return time.Unix(unixSec, 0).In(taipei).Format("2006-01-02")
}
