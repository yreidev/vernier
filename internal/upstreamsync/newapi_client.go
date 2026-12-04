package upstreamsync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/notify"

	"github.com/google/uuid"
	"github.com/imroc/req/v3"
	"github.com/tidwall/gjson"
)

const (
	// DefaultHTTPTimeout bounds each upstream sync/probe HTTP request.
	DefaultHTTPTimeout = 12 * time.Second
	maxResponseBytes   = 8 << 20 // 8 MiB safety cap
)

var (
	ErrNotFound     = errors.New("resource not found")
	ErrInvalidInput = errors.New("invalid input")
	ErrUpstreamHTTP = errors.New("upstream request failed")
)

// Store defines the persistence operations required by the upstream sync & ratio probe engine.
type Store interface {
	ListUpstreams(ctx context.Context) ([]domain.Upstream, error)
	GetUpstream(ctx context.Context, id string) (*domain.Upstream, error)
	UpdateUpstream(ctx context.Context, u *domain.Upstream) error

	GetUpstreamKey(ctx context.Context, keyID string) (*domain.UpstreamKey, error)
	CreateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) error
	UpdateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) error

	ListRouteGroups(ctx context.Context) ([]domain.RouteGroup, error)
	CreateRouteGroup(ctx context.Context, g *domain.RouteGroup) error

	ReplaceKeyGroups(ctx context.Context, keyID string, groupIDs []string) error
	UpdateUpstreamMgmtAuthAndSync(ctx context.Context, upstreamID string, mgmtUserID string, mgmtTokenPlain string, syncCfg *domain.UpstreamSyncConfig) (*domain.Upstream, error)
	UpdateUpstreamKeyRatio(ctx context.Context, keyID string, multiplier float64, upstreamGroup string, ratioSource string, syncedAt time.Time) (*domain.UpstreamKey, error)

	UpdateUpstreamBalanceSnapshot(ctx context.Context, upstreamID string, snap *domain.BalanceSnapshot) error
	UpdateUpstreamKeyBalanceSnapshot(ctx context.Context, keyID string, snap *domain.BalanceSnapshot) error
	SetUpstreamKeyEnabled(ctx context.Context, keyID string, enabled bool) error
}

// Option customizes a Service instance.
type Option func(*Service)

// WithHTTPTimeout overrides the per-request HTTP timeout (default 12s).
func WithHTTPTimeout(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.timeout = d
		}
	}
}

// WithNowFn overrides the wall-clock provider for deterministic testing.
func WithNowFn(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
		}
	}
}

// Service coordinates model catalog discovery, multi-platform ratio probing,
// and New-API / Veloera / One-API managed group synchronization.
type Service struct {
	store            Store
	routing          domain.RoutingProvider
	timeout          time.Duration
	nowFn            func() time.Time
	eventSink        func(domain.SystemEvent)
	balanceAlertSink func(context.Context, []notify.BalanceAlertEvent)

	mu                sync.RWMutex
	clients           map[string]*req.Client
	noRedirectClients map[string]*req.Client

	balanceMu       sync.Mutex
	balancePacing   time.Duration
	cchSessions     map[string]*cchSessionEntry
	balanceInflight map[string]*balanceFlightCall
}

// NewService constructs an upstream sync service decoupled via Store and RoutingProvider ports.
func NewService(store Store, routing domain.RoutingProvider, opts ...Option) *Service {
	s := &Service{
		store:             store,
		routing:           routing,
		timeout:           DefaultHTTPTimeout,
		nowFn:             time.Now,
		clients:           make(map[string]*req.Client),
		noRedirectClients: make(map[string]*req.Client),
		balancePacing:     DefaultBalancePacing,
		cchSessions:       make(map[string]*cchSessionEntry),
		balanceInflight:   make(map[string]*balanceFlightCall),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) reloadRouting(ctx context.Context) {
	if s.routing != nil {
		_ = s.routing.Reload(ctx)
	}
}

func (s *Service) getHTTPClient(proxyURL string) (*req.Client, error) {
	return s.getHTTPClientWithRedirect(proxyURL, true)
}

func (s *Service) getNoRedirectHTTPClient(proxyURL string) (*req.Client, error) {
	return s.getHTTPClientWithRedirect(proxyURL, false)
}

func (s *Service) getHTTPClientWithRedirect(proxyURL string, followRedirects bool) (*req.Client, error) {
	proxyKey := strings.TrimSpace(proxyURL)
	if proxyKey != "" {
		u, err := url.Parse(proxyKey)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("%w: invalid proxyUrl %q", ErrInvalidInput, proxyKey)
		}
	}

	s.mu.RLock()
	pool := s.clients
	if !followRedirects {
		pool = s.noRedirectClients
	}
	if c, ok := pool[proxyKey]; ok {
		s.mu.RUnlock()
		return c, nil
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	pool = s.clients
	if !followRedirects {
		pool = s.noRedirectClients
	}
	if c, ok := pool[proxyKey]; ok {
		return c, nil
	}

	timeout := s.timeout
	if timeout <= 0 {
		timeout = DefaultHTTPTimeout
	}
	c := req.C().
		SetTimeout(timeout).
		SetCookieJar(nil).
		EnableKeepAlives().
		EnableCompression().
		DisableAutoReadResponse().
		SetTLSHandshakeTimeout(8 * time.Second)
	c.Transport.IdleConnTimeout = 60 * time.Second
	c.Transport.MaxIdleConns = 32
	c.Transport.MaxIdleConnsPerHost = 8
	if !followRedirects {
		c.SetRedirectPolicy(req.NoRedirectPolicy())
	}
	if proxyKey != "" {
		c.SetProxyURL(proxyKey)
	}
	pool[proxyKey] = c
	return c, nil
}

func (s *Service) doJSONRequest(
	ctx context.Context,
	method string,
	targetURL string,
	proxyURL string,
	headers http.Header,
	reqBody any,
) (int, []byte, error) {
	code, _, body, err := s.doHTTPRequestWithHeaders(ctx, method, targetURL, proxyURL, headers, reqBody, false, maxResponseBytes)
	return code, body, err
}

func (s *Service) doHTTPRequestWithHeaders(
	ctx context.Context,
	method string,
	targetURL string,
	proxyURL string,
	headers http.Header,
	reqBody any,
	noRedirect bool,
	limitBytes int64,
) (int, http.Header, []byte, error) {
	var (
		client *req.Client
		err    error
	)
	if noRedirect {
		client, err = s.getNoRedirectHTTPClient(proxyURL)
	} else {
		client, err = s.getHTTPClient(proxyURL)
	}
	if err != nil {
		return 0, nil, nil, err
	}

	r := client.R().SetContext(ctx)
	for k, vals := range headers {
		for _, v := range vals {
			r.SetHeader(k, v)
		}
	}
	if reqBody != nil {
		switch b := reqBody.(type) {
		case []byte:
			if r.Headers.Get("Content-Type") == "" {
				r.SetHeader("Content-Type", "application/json")
			}
			r.SetBodyBytes(b)
		case string:
			if r.Headers.Get("Content-Type") == "" {
				r.SetHeader("Content-Type", "application/json")
			}
			r.SetBodyString(b)
		default:
			raw, err := json.Marshal(reqBody)
			if err != nil {
				return 0, nil, nil, fmt.Errorf("marshal request body: %w", err)
			}
			if r.Headers.Get("Content-Type") == "" {
				r.SetHeader("Content-Type", "application/json")
			}
			r.SetBodyBytes(raw)
		}
	}

	var resp *req.Response
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodPost:
		resp, err = r.Post(targetURL)
	case http.MethodPut:
		resp, err = r.Put(targetURL)
	default:
		resp, err = r.Get(targetURL)
	}
	if err != nil {
		if resp != nil && resp.Response != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return 0, nil, nil, fmt.Errorf("%w: %v", ErrUpstreamHTTP, err)
	}
	if resp == nil || resp.Response == nil || resp.Body == nil {
		return 0, nil, nil, fmt.Errorf("%w: empty HTTP response", ErrUpstreamHTTP)
	}
	defer resp.Body.Close()

	if limitBytes <= 0 {
		limitBytes = maxResponseBytes
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, limitBytes))
	if readErr != nil {
		return resp.StatusCode, resp.Header.Clone(), nil, fmt.Errorf("%w: read response body: %v", ErrUpstreamHTTP, readErr)
	}
	return resp.StatusCode, resp.Header.Clone(), body, nil
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// normalizeSiteRoot strips trailing slashes and API version suffixes (/v1, /v1beta)
// so management endpoints (/api/...) work regardless of how BaseURL was entered.
func normalizeSiteRoot(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	switch {
	case strings.HasSuffix(b, "/v1beta"):
		b = strings.TrimSuffix(b, "/v1beta")
	case strings.HasSuffix(b, "/v1"):
		b = strings.TrimSuffix(b, "/v1")
	}
	return strings.TrimRight(b, "/")
}

// normalizeV1Base returns "{root}/v1" without duplicating /v1.
func normalizeV1Base(baseURL string) string {
	root := normalizeSiteRoot(baseURL)
	if root == "" {
		return ""
	}
	return root + "/v1"
}

// BuildNewAPIMgmtHeaders constructs system access token headers compatible across
// New-API, Veloera, VoAPI, Rix-API, and One-API forks.
func BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID string, extra map[string]string) http.Header {
	hdr := make(http.Header)
	hdr.Set("Accept", "application/json")
	for k, v := range extra {
		if strings.TrimSpace(k) != "" {
			hdr.Set(k, v)
		}
	}
	tok := strings.TrimSpace(mgmtToken)
	if tok != "" {
		if !strings.HasPrefix(strings.ToLower(tok), "bearer ") {
			tok = "Bearer " + tok
		}
		hdr.Set("Authorization", tok)
	}
	uid := strings.TrimSpace(mgmtUserID)
	if uid != "" {
		hdr.Set("New-Api-User", uid)
		hdr.Set("Veloera-User", uid)
		hdr.Set("VoApi-User", uid)
		hdr.Set("Rix-Api-User", uid)
	}
	return hdr
}

// --- New-API / Veloera / One-API Client Types & Parsers ---

type newAPIGroupMeta struct {
	Name        string
	Description string
	Ratio       float64
	IsAuto      bool
}

type newAPIPricingModel struct {
	ModelName     string
	EnableGroups  []string
	EndpointTypes []string
}

type newAPIPricingData struct {
	GroupRatios  map[string]newAPIGroupMeta
	UsableGroups map[string]string
	Models       []newAPIPricingModel
}

type newAPITokenItem struct {
	ID             int64
	Name           string
	Key            string
	Status         int
	Group          string
	RemainQuota    int64
	UsedQuota      int64
	UnlimitedQuota bool
	ExpiredTime    int64
}

type newAPIUserSelfInfo struct {
	Group     string
	Quota     int64
	UsedQuota int64
	Username  string
}

func (s *Service) fetchNewAPIUserSelf(ctx context.Context, baseURL, proxyURL, mgmtToken, mgmtUserID string, extra map[string]string) (string, error) {
	info, err := s.fetchNewAPIUserSelfInfo(ctx, baseURL, proxyURL, mgmtToken, mgmtUserID, extra)
	if err != nil {
		return "", err
	}
	return info.Group, nil
}

func (s *Service) fetchNewAPIUserSelfInfo(ctx context.Context, baseURL, proxyURL, mgmtToken, mgmtUserID string, extra map[string]string) (*newAPIUserSelfInfo, error) {
	root := normalizeSiteRoot(baseURL)
	if root == "" {
		return nil, fmt.Errorf("%w: baseUrl is empty", ErrInvalidInput)
	}
	hdr := BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID, extra)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/user/self", proxyURL, hdr, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("%w: GET /api/user/self HTTP %d: %s", ErrUpstreamHTTP, code, extractUpstreamErrMsg(body))
	}
	parsed := gjson.ParseBytes(body)
	if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
		return nil, fmt.Errorf("%w: GET /api/user/self failed: %s", ErrUpstreamHTTP, extractUpstreamErrMsg(body))
	}
	data := parsed.Get("data")
	return &newAPIUserSelfInfo{
		Group:     strings.TrimSpace(data.Get("group").String()),
		Quota:     data.Get("quota").Int(),
		UsedQuota: data.Get("used_quota").Int(),
		Username:  strings.TrimSpace(data.Get("username").String()),
	}, nil
}

func (s *Service) fetchNewAPIQuotaPerUnit(ctx context.Context, baseURL, proxyURL string, extra map[string]string) (float64, string) {
	const defaultQuotaPerUnit = 500000.0
	root := normalizeSiteRoot(baseURL)
	if root == "" {
		return defaultQuotaPerUnit, "USD"
	}
	hdr := BuildNewAPIMgmtHeaders("", "", extra)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/status", proxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		return defaultQuotaPerUnit, "USD"
	}
	parsed := gjson.ParseBytes(body)
	qpu := parsed.Get("data.quota_per_unit").Float()
	if qpu <= 0 {
		qpu = defaultQuotaPerUnit
	}
	currency := "USD"
	displayType := strings.ToUpper(strings.TrimSpace(parsed.Get("data.quota_display_type").String()))
	switch displayType {
	case "CNY", "RMB":
		currency = "CNY"
	}
	return qpu, currency
}

func (s *Service) fetchNewAPISelfGroups(ctx context.Context, baseURL, proxyURL, mgmtToken, mgmtUserID string, extra map[string]string) (map[string]newAPIGroupMeta, error) {
	root := normalizeSiteRoot(baseURL)
	if root == "" {
		return nil, fmt.Errorf("%w: baseUrl is empty", ErrInvalidInput)
	}
	hdr := BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID, extra)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/user/self/groups", proxyURL, hdr, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("%w: GET /api/user/self/groups HTTP %d: %s", ErrUpstreamHTTP, code, extractUpstreamErrMsg(body))
	}
	parsed := gjson.ParseBytes(body)
	if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
		return nil, fmt.Errorf("%w: GET /api/user/self/groups rejected: %s", ErrUpstreamHTTP, extractUpstreamErrMsg(body))
	}

	out := make(map[string]newAPIGroupMeta)
	data := parsed.Get("data")
	if data.IsObject() {
		data.ForEach(func(k, v gjson.Result) bool {
			name := strings.TrimSpace(k.String())
			if name == "" {
				return true
			}
			meta := parseGroupMetaEntry(name, v)
			out[name] = meta
			return true
		})
	}
	return out, nil
}

func parseGroupMetaEntry(name string, v gjson.Result) newAPIGroupMeta {
	meta := newAPIGroupMeta{
		Name:   name,
		Ratio:  1.0,
		IsAuto: strings.EqualFold(name, "auto"),
	}
	if v.IsObject() {
		meta.Description = strings.TrimSpace(v.Get("desc").String())
		if meta.Description == "" {
			meta.Description = strings.TrimSpace(v.Get("description").String())
		}
		r := v.Get("ratio")
		switch r.Type {
		case gjson.String:
			rs := strings.TrimSpace(r.String())
			if strings.EqualFold(rs, "auto") {
				meta.IsAuto = true
				meta.Ratio = 1.0
			} else if f, err := strconv.ParseFloat(rs, 64); err == nil {
				meta.Ratio = f
			}
		case gjson.Number:
			meta.Ratio = r.Float()
		}
		if v.Get("is_auto").Bool() {
			meta.IsAuto = true
		}
	} else if v.Type == gjson.String {
		rs := strings.TrimSpace(v.String())
		if strings.EqualFold(rs, "auto") {
			meta.IsAuto = true
			meta.Ratio = 1.0
		} else if f, err := strconv.ParseFloat(rs, 64); err == nil {
			meta.Ratio = f
		}
	} else if v.Type == gjson.Number {
		meta.Ratio = v.Float()
	}
	return meta
}

func (s *Service) fetchNewAPIPricing(ctx context.Context, baseURL, proxyURL, mgmtToken, mgmtUserID string, extra map[string]string) (*newAPIPricingData, error) {
	root := normalizeSiteRoot(baseURL)
	if root == "" {
		return nil, fmt.Errorf("%w: baseUrl is empty", ErrInvalidInput)
	}
	hdr := BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID, extra)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/pricing", proxyURL, hdr, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("%w: GET /api/pricing HTTP %d: %s", ErrUpstreamHTTP, code, extractUpstreamErrMsg(body))
	}

	parsed := gjson.ParseBytes(body)
	if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
		return nil, fmt.Errorf("%w: GET /api/pricing failed: %s", ErrUpstreamHTTP, extractUpstreamErrMsg(body))
	}

	res := &newAPIPricingData{
		GroupRatios:  make(map[string]newAPIGroupMeta),
		UsableGroups: make(map[string]string),
	}

	if ug := parsed.Get("usable_group"); ug.IsObject() {
		ug.ForEach(func(k, v gjson.Result) bool {
			name := strings.TrimSpace(k.String())
			if name != "" {
				res.UsableGroups[name] = strings.TrimSpace(v.String())
			}
			return true
		})
	}

	if gr := parsed.Get("group_ratio"); gr.IsObject() {
		gr.ForEach(func(k, v gjson.Result) bool {
			name := strings.TrimSpace(k.String())
			if name == "" {
				return true
			}
			meta := parseGroupMetaEntry(name, v)
			if desc, ok := res.UsableGroups[name]; ok && meta.Description == "" {
				meta.Description = desc
			}
			res.GroupRatios[name] = meta
			return true
		})
	}

	if data := parsed.Get("data"); data.IsArray() {
		data.ForEach(func(_, item gjson.Result) bool {
			modelName := strings.TrimSpace(item.Get("model_name").String())
			if modelName == "" {
				modelName = strings.TrimSpace(item.Get("id").String())
			}
			if modelName == "" {
				return true
			}
			var groups []string
			if eg := item.Get("enable_groups"); eg.IsArray() {
				eg.ForEach(func(_, g gjson.Result) bool {
					gs := strings.TrimSpace(g.String())
					if gs != "" {
						groups = append(groups, gs)
					}
					return true
				})
			}
			var endpoints []string
			if et := item.Get("supported_endpoint_types"); et.IsArray() {
				et.ForEach(func(_, e gjson.Result) bool {
					es := strings.TrimSpace(e.String())
					if es != "" {
						endpoints = append(endpoints, es)
					}
					return true
				})
			}
			res.Models = append(res.Models, newAPIPricingModel{
				ModelName:     modelName,
				EnableGroups:  groups,
				EndpointTypes: endpoints,
			})
			return true
		})
	}

	// Ensure usable_group entries that also exist in models (such as "auto") are represented if group_ratio omitted them.
	for gName, desc := range res.UsableGroups {
		if _, exists := res.GroupRatios[gName]; !exists && strings.EqualFold(gName, "auto") {
			res.GroupRatios[gName] = newAPIGroupMeta{
				Name:        gName,
				Description: desc,
				Ratio:       1.0,
				IsAuto:      true,
			}
		}
	}

	return res, nil
}

func (s *Service) fetchNewAPIUserModels(ctx context.Context, baseURL, proxyURL, mgmtToken, mgmtUserID string, extra map[string]string, group string) ([]string, error) {
	root := normalizeSiteRoot(baseURL)
	if root == "" {
		return nil, fmt.Errorf("%w: baseUrl is empty", ErrInvalidInput)
	}
	target := root + "/api/user/models"
	if strings.TrimSpace(group) != "" {
		target += "?group=" + url.QueryEscape(strings.TrimSpace(group))
	}
	hdr := BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID, extra)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, target, proxyURL, hdr, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("%w: GET /api/user/models HTTP %d: %s", ErrUpstreamHTTP, code, extractUpstreamErrMsg(body))
	}
	parsed := gjson.ParseBytes(body)
	if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
		return nil, fmt.Errorf("%w: GET /api/user/models failed: %s", ErrUpstreamHTTP, extractUpstreamErrMsg(body))
	}
	var models []string
	data := parsed.Get("data")
	if data.IsArray() {
		data.ForEach(func(_, item gjson.Result) bool {
			if item.Type == gjson.String {
				models = append(models, item.String())
			} else if id := item.Get("id").String(); id != "" {
				models = append(models, id)
			} else if mn := item.Get("model_name").String(); mn != "" {
				models = append(models, mn)
			}
			return true
		})
	}
	return dedupAndSortStrings(models), nil
}

func (s *Service) fetchNewAPITokens(ctx context.Context, baseURL, proxyURL, mgmtToken, mgmtUserID string, extra map[string]string) ([]newAPITokenItem, error) {
	root := normalizeSiteRoot(baseURL)
	if root == "" {
		return nil, fmt.Errorf("%w: baseUrl is empty", ErrInvalidInput)
	}
	hdr := BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID, extra)
	target := root + "/api/token/?p=0&page_size=100"
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, target, proxyURL, hdr, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("%w: GET /api/token/ HTTP %d: %s", ErrUpstreamHTTP, code, extractUpstreamErrMsg(body))
	}
	parsed := gjson.ParseBytes(body)
	if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
		return nil, fmt.Errorf("%w: GET /api/token/ rejected: %s", ErrUpstreamHTTP, extractUpstreamErrMsg(body))
	}

	data := parsed.Get("data")
	var arr gjson.Result
	switch {
	case data.IsArray():
		arr = data
	case data.Get("items").IsArray():
		arr = data.Get("items")
	case data.Get("data").IsArray():
		arr = data.Get("data")
	}

	var out []newAPITokenItem
	if arr.IsArray() {
		arr.ForEach(func(_, item gjson.Result) bool {
			id := item.Get("id").Int()
			status := int(item.Get("status").Int())
			if !item.Get("status").Exists() {
				status = 1
			}
			out = append(out, newAPITokenItem{
				ID:             id,
				Name:           strings.TrimSpace(item.Get("name").String()),
				Key:            strings.TrimSpace(item.Get("key").String()),
				Status:         status,
				Group:          strings.TrimSpace(item.Get("group").String()),
				RemainQuota:    item.Get("remain_quota").Int(),
				UsedQuota:      item.Get("used_quota").Int(),
				UnlimitedQuota: item.Get("unlimited_quota").Bool(),
				ExpiredTime:    item.Get("expired_time").Int(),
			})
			return true
		})
	}
	return out, nil
}

func (s *Service) createNewAPIToken(ctx context.Context, baseURL, proxyURL, mgmtToken, mgmtUserID string, extra map[string]string, group string) (*newAPITokenItem, error) {
	root := normalizeSiteRoot(baseURL)
	hdr := BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID, extra)
	payload := map[string]any{
		"name":                 "vernier [" + group + "]",
		"group":                group,
		"remain_quota":         500000,
		"expired_time":         -1,
		"unlimited_quota":      true,
		"model_limits_enabled": false,
	}
	code, body, err := s.doJSONRequest(ctx, http.MethodPost, root+"/api/token/", proxyURL, hdr, payload)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK && code != http.StatusCreated {
		return nil, fmt.Errorf("%w: POST /api/token/ HTTP %d: %s", ErrUpstreamHTTP, code, extractUpstreamErrMsg(body))
	}
	if gjson.ValidBytes(body) {
		parsed := gjson.ParseBytes(body)
		if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
			return nil, fmt.Errorf("%w: POST /api/token/ rejected: %s", ErrUpstreamHTTP, extractUpstreamErrMsg(body))
		}
		if d := parsed.Get("data"); d.IsObject() && d.Get("id").Int() > 0 {
			return &newAPITokenItem{
				ID:     d.Get("id").Int(),
				Name:   strings.TrimSpace(d.Get("name").String()),
				Key:    strings.TrimSpace(d.Get("key").String()),
				Status: 1,
				Group:  group,
			}, nil
		}
	}
	return nil, nil
}

// fetchNewAPITokenPlainSecret fetches the full plaintext secret for a New-API token:
// 1. POST /api/token/{id}/key
// 2. Fallback GET /api/token/{id}/key
// 3. Fallback unmasked fallbackKey from token listing
// Automatically prepends "sk-" when missing.
func (s *Service) fetchNewAPITokenPlainSecret(
	ctx context.Context,
	baseURL string,
	proxyURL string,
	mgmtToken string,
	mgmtUserID string,
	extra map[string]string,
	tokenID int64,
	fallbackKey string,
) (string, error) {
	root := normalizeSiteRoot(baseURL)
	hdr := BuildNewAPIMgmtHeaders(mgmtToken, mgmtUserID, extra)

	if tokenID > 0 {
		keyURL := fmt.Sprintf("%s/api/token/%d/key", root, tokenID)
		if code, body, err := s.doJSONRequest(ctx, http.MethodPost, keyURL, proxyURL, hdr, map[string]any{}); err == nil && code == http.StatusOK {
			if k := extractTokenSecretFromBody(body); k != "" {
				return ensureSKPrefix(k), nil
			}
		}
		if code, body, err := s.doJSONRequest(ctx, http.MethodGet, keyURL, proxyURL, hdr, nil); err == nil && code == http.StatusOK {
			if k := extractTokenSecretFromBody(body); k != "" {
				return ensureSKPrefix(k), nil
			}
		}
	}

	fk := strings.TrimSpace(fallbackKey)
	if fk != "" && !isMaskedKey(fk) {
		return ensureSKPrefix(fk), nil
	}
	return "", fmt.Errorf("%w: unable to retrieve plaintext key for New-API token %d", ErrUpstreamHTTP, tokenID)
}

func extractTokenSecretFromBody(body []byte) string {
	if !gjson.ValidBytes(body) {
		return ""
	}
	parsed := gjson.ParseBytes(body)
	if okRes := parsed.Get("success"); okRes.Exists() && !okRes.Bool() {
		return ""
	}
	data := parsed.Get("data")
	if data.Type == gjson.String {
		s := strings.TrimSpace(data.String())
		if s != "" && !isMaskedKey(s) {
			return s
		}
	}
	if data.IsObject() {
		if k := strings.TrimSpace(data.Get("key").String()); k != "" && !isMaskedKey(k) {
			return k
		}
	}
	if k := strings.TrimSpace(parsed.Get("key").String()); k != "" && !isMaskedKey(k) {
		return k
	}
	return ""
}

func ensureSKPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "sk-") {
		return s
	}
	return "sk-" + s
}

func stripSKPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	return strings.TrimPrefix(s, "sk-")
}

func isMaskedKey(s string) bool {
	return strings.Contains(s, "*") || strings.Contains(s, "...") || strings.Contains(s, "…")
}

// matchTokenSecret matches a local plaintext key against a New-API token's `key` field
// (which may be full plaintext without "sk-" or masked like "abcd************wxyz").
func matchTokenSecret(secretPlain, tokenKey string) (exact bool, masked bool) {
	s := stripSKPrefix(secretPlain)
	tk := stripSKPrefix(tokenKey)
	if s == "" || tk == "" {
		return false, false
	}
	if s == tk {
		return true, false
	}
	if !isMaskedKey(tk) {
		return false, false
	}

	// Extract unmasked prefix and suffix around the mask run.
	firstMask := -1
	lastMask := -1
	for i := 0; i < len(tk); i++ {
		if tk[i] == '*' || tk[i] == '.' {
			if firstMask == -1 {
				firstMask = i
			}
			lastMask = i
		}
	}
	if firstMask <= 0 || lastMask < firstMask || lastMask >= len(tk)-1 {
		return false, false
	}
	prefix := tk[:firstMask]
	suffix := tk[lastMask+1:]
	if len(prefix) < 2 || len(suffix) < 2 || len(prefix)+len(suffix) < 5 {
		return false, false
	}
	if len(s) >= len(prefix)+len(suffix) && strings.HasPrefix(s, prefix) && strings.HasSuffix(s, suffix) {
		return false, true
	}
	return false, false
}

func inferProtocolsFromEndpoints(endpointTypes []string, fallback domain.Protocol) []domain.Protocol {
	seen := make(map[domain.Protocol]bool)
	var ordered []domain.Protocol
	add := func(p domain.Protocol) {
		if p != "" && !seen[p] {
			seen[p] = true
			ordered = append(ordered, p)
		}
	}
	for _, raw := range endpointTypes {
		t := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case strings.Contains(t, "anthropic") || strings.Contains(t, "claude"):
			add(domain.ProtocolAnthropic)
		case strings.Contains(t, "response"):
			add(domain.ProtocolOpenAIResponses)
		case strings.Contains(t, "gemini") || strings.Contains(t, "google"):
			add(domain.ProtocolGemini)
		case strings.Contains(t, "openai") || strings.Contains(t, "chat"):
			add(domain.ProtocolOpenAIChat)
		}
	}
	if len(ordered) == 0 && fallback != "" {
		add(fallback)
	}
	if ordered == nil {
		ordered = []domain.Protocol{}
	}
	return ordered
}

func extractUpstreamErrMsg(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return "上游返回空响应"
	}
	if gjson.ValidBytes(body) {
		p := gjson.ParseBytes(body)
		for _, path := range []string{"error.message", "message", "msg", "detail", "error.code", "error"} {
			v := p.Get(path)
			if v.Exists() && v.Type == gjson.String && strings.TrimSpace(v.String()) != "" {
				return truncateStr(strings.TrimSpace(v.String()), 160)
			}
		}
		return "上游返回异常 JSON 响应"
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html") {
		if idx := strings.Index(lower, "<title>"); idx >= 0 {
			rest := trimmed[idx+len("<title>"):]
			if end := strings.Index(strings.ToLower(rest), "</title>"); end > 0 {
				if title := strings.TrimSpace(rest[:end]); title != "" {
					return truncateStr(title, 120)
				}
			}
		}
		return "上游网关返回 HTML 错误页"
	}
	return truncateStr(strings.Join(strings.Fields(trimmed), " "), 160)
}

func truncateStr(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

func dedupAndSortStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	set := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" {
			set[s] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func maskSecretHint(plain string) string {
	n := len(plain)
	if n <= 8 {
		if n <= 2 {
			return "***"
		}
		return plain[:2] + "..."
	}
	if n <= 12 {
		return plain[:4] + "..." + plain[n-3:]
	}
	return plain[:6] + "..." + plain[n-4:]
}

func newSyncEntityID(prefix string) string {
	if id, err := uuid.NewV7(); err == nil {
		return prefix + "_" + strings.ReplaceAll(id.String(), "-", "")
	}
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return prefix + "_" + hex.EncodeToString(buf)
}
