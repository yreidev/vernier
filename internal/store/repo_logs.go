package store

import (
	"context"
	"github.com/uptrace/bun"
	"github.com/yreidev/vernier/internal/domain"
	"math"
	"sort"
	"strings"
	"time"
)

func (s *Store) InsertRequestLogs(ctx context.Context, logs []domain.RequestLog) error {
	if len(logs) == 0 {
		return nil
	}
	rows := make([]requestLogRow, 0, len(logs))
	for _, l := range logs {
		rows = append(rows, requestLogRowFromDomain(l))
	}
	_, err := s.db.NewInsert().Model(&rows).Exec(ctx)
	return mapDBError(err)
}

// InsertRequestLogsWithUsage inserts a batch of request logs and synchronously accumulates
// per-client_key usage counters in a single atomic transaction.
func (s *Store) InsertRequestLogsWithUsage(ctx context.Context, logs []domain.RequestLog) error {
	if len(logs) == 0 {
		return nil
	}

	type usageDelta struct {
		requests        int64
		inputTokens     int64
		outputTokens    int64
		cacheReadTokens int64
		lastUsedAt      time.Time
	}

	rows := make([]requestLogRow, 0, len(logs))
	deltas := make(map[string]*usageDelta)
	for _, l := range logs {
		row := requestLogRowFromDomain(l)
		rows = append(rows, row)
		if row.ClientKeyID == "" {
			continue
		}
		d, ok := deltas[row.ClientKeyID]
		if !ok {
			d = &usageDelta{}
			deltas[row.ClientKeyID] = d
		}
		d.requests++
		d.inputTokens += row.InputTokens
		d.outputTokens += row.OutputTokens
		d.cacheReadTokens += row.CacheReadTokens
		if row.CreatedAt.After(d.lastUsedAt) {
			d.lastUsedAt = row.CreatedAt
		}
	}

	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(&rows).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		for clientKeyID, d := range deltas {
			if _, err := tx.NewUpdate().
				Model((*clientKeyRow)(nil)).
				Set("total_requests = total_requests + ?", d.requests).
				Set("total_input_tokens = total_input_tokens + ?", d.inputTokens).
				Set("total_output_tokens = total_output_tokens + ?", d.outputTokens).
				Set("total_cache_read_tokens = total_cache_read_tokens + ?", d.cacheReadTokens).
				Set("last_used_at = ?", d.lastUsedAt).
				Set("updated_at = ?", d.lastUsedAt).
				Where("id = ?", clientKeyID).
				Exec(ctx); err != nil {
				return mapDBError(err)
			}
		}
		return nil
	})
}

func (s *Store) ListRequestLogs(ctx context.Context, filter RequestLogFilter) (*RequestLogPage, error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize < 1 {
		pageSize = 30
	}
	if pageSize > 200 {
		pageSize = 200
	}

	applyFilters := func(q *bun.SelectQuery) *bun.SelectQuery {
		switch strings.ToLower(strings.TrimSpace(filter.Status)) {
		case "success":
			q = q.Where("status_code >= 200 AND status_code < 400 AND error_class = ''")
		case "error":
			q = q.Where("(status_code >= 400 OR error_class != '')")
		case "hedged":
			q = q.Where("hedged = ?", true)
		case "cache_hit":
			q = q.Where("(cache_affinity_hit = ? OR cache_read_tokens > 0)", true)
		case "canceled":
			q = q.Where("(status_code = 499 OR error_class = ?)", string(domain.ErrClassClientCanceled))
		case "stream_aborted":
			q = q.Where("error_class = ?", string(domain.ErrClassStreamAborted))
		}
		if proto := strings.TrimSpace(filter.Protocol); proto != "" {
			q = q.Where("(inbound_protocol = ? OR upstream_protocol = ?)", proto, proto)
		}
		if op := strings.ToLower(strings.TrimSpace(filter.Operation)); op != "" {
			q = q.Where("LOWER(operation) = ?", op)
		}
		if model := strings.ToLower(strings.TrimSpace(filter.Model)); model != "" {
			like := "%" + model + "%"
			q = q.Where("(LOWER(requested_model) LIKE ? OR LOWER(upstream_model) LIKE ?)", like, like)
		}
		if groupID := strings.TrimSpace(filter.GroupID); groupID != "" {
			q = q.Where("group_id = ?", groupID)
		}
		if upstreamID := strings.TrimSpace(filter.UpstreamID); upstreamID != "" {
			q = q.Where("upstream_id = ?", upstreamID)
		}
		if upstreamKeyID := strings.TrimSpace(filter.UpstreamKeyID); upstreamKeyID != "" {
			q = q.Where("upstream_key_id = ?", upstreamKeyID)
		}
		if clientKeyID := strings.TrimSpace(filter.ClientKeyID); clientKeyID != "" {
			q = q.Where("client_key_id = ?", clientKeyID)
		}
		if errClass := strings.TrimSpace(filter.ErrorClass); errClass != "" {
			q = q.Where("error_class = ?", errClass)
		}
		if query := strings.ToLower(strings.TrimSpace(filter.Query)); query != "" {
			like := "%" + query + "%"
			q = q.Where("(LOWER(id) LIKE ? OR LOWER(error_message) LIKE ?)", like, like)
		}
		return q
	}

	total, err := applyFilters(s.db.NewSelect().Model((*requestLogRow)(nil))).Count(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	var rows []requestLogRow
	err = applyFilters(s.db.NewSelect().Model(&rows)).
		ExcludeColumn("score_trace_json", "attempt_trail_json").
		OrderExpr("created_at DESC, id DESC").
		Limit(int64(pageSize)).
		Offset(int64((page - 1) * pageSize)).
		Scan(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	items := make([]domain.RequestLog, 0, len(rows))
	for _, r := range rows {
		items = append(items, r.toDomain(false))
	}

	return &RequestLogPage{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func (s *Store) GetRequestLog(ctx context.Context, id string) (*domain.RequestLog, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row requestLogRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain(true)
	return &out, nil
}

// PruneRequestLogs enforces INV-STORE-02: deletes records older than retentionDays
// and trims oldest rows beyond maxRows using SQLite & PostgreSQL compatible SQL.
func (s *Store) PruneRequestLogs(ctx context.Context, retentionDays int, maxRows int) (int64, error) {
	return s.PruneRequestLogsAt(ctx, retentionDays, maxRows, time.Now().UTC())
}

// PruneRequestLogsAt performs INV-STORE-02 pruning relative to a supplied reference timestamp.
func (s *Store) PruneRequestLogsAt(ctx context.Context, retentionDays int, maxRows int, now time.Time) (int64, error) {
	var totalDeleted int64

	if retentionDays > 0 {
		cutoff := now.UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
		res, err := s.db.NewDelete().
			Model((*requestLogRow)(nil)).
			Where("created_at < ?", cutoff).
			Exec(ctx)
		if err != nil {
			return totalDeleted, mapDBError(err)
		}
		if n, err := res.RowsAffected(); err == nil {
			totalDeleted += n
		}
	}

	if maxRows > 0 {
		const chunkSize int64 = 5000
		for {
			var deleted int64
			err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
				subq := tx.NewSelect().
					Model((*requestLogRow)(nil)).
					Column("id").
					OrderExpr("created_at DESC, id DESC").
					Limit(chunkSize).
					Offset(int64(maxRows))
				res, err := tx.NewDelete().
					Model((*requestLogRow)(nil)).
					Where("id IN (?)", subq).
					Exec(ctx)
				if err != nil {
					return mapDBError(err)
				}
				n, _ := res.RowsAffected()
				deleted = n
				return nil
			})
			if err != nil {
				return totalDeleted, err
			}
			totalDeleted += deleted
			if deleted < chunkSize {
				break
			}
		}
	}

	return totalDeleted, nil
}

// OverviewStats aggregates KPI metrics and time-series buckets over the last windowMinutes.
func (s *Store) OverviewStats(ctx context.Context, windowMinutes int) (*OverviewStats, error) {
	return s.OverviewStatsAt(ctx, windowMinutes, time.Now().UTC())
}

// OverviewStatsAt aggregates KPI metrics and time-series buckets ending at now.
func (s *Store) OverviewStatsAt(ctx context.Context, windowMinutes int, now time.Time) (*OverviewStats, error) {
	if windowMinutes <= 0 {
		windowMinutes = 60
	}
	if windowMinutes < 5 {
		windowMinutes = 5
	}
	if windowMinutes > 1440 {
		windowMinutes = 1440
	}

	now = now.UTC()
	windowStart := now.Add(-time.Duration(windowMinutes) * time.Minute)
	bucketDur := chooseBucketDuration(windowMinutes)

	type logMetricRow struct {
		bun.BaseModel `bun:"table:request_logs,alias:rl"`

		CreatedAt        time.Time `bun:"created_at"`
		StatusCode       int       `bun:"status_code"`
		ErrorClass       string    `bun:"error_class"`
		Hedged           bool      `bun:"hedged"`
		HedgeWon         bool      `bun:"hedge_won"`
		CacheAffinityHit bool      `bun:"cache_affinity_hit"`
		TTFTMs           int64     `bun:"ttft_ms"`
		TotalMs          int64     `bun:"total_ms"`
		OutputTokens     int64     `bun:"output_tokens"`
		CacheReadTokens  int64     `bun:"cache_read_tokens"`
	}

	var rows []logMetricRow
	err := s.db.NewSelect().
		Model(&rows).
		Where("created_at >= ? AND created_at <= ?", windowStart, now).
		OrderExpr("created_at ASC").
		Scan(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	type bucketAcc struct {
		ts        time.Time
		requests  int64
		errors    int64
		cacheHits int64
		ttfts     []float64
	}

	firstBucket := windowStart.Truncate(bucketDur)
	lastBucket := now.Truncate(bucketDur)
	var bucketKeys []time.Time
	buckets := make(map[time.Time]*bucketAcc)
	for ts := firstBucket; !ts.After(lastBucket); ts = ts.Add(bucketDur) {
		bucketKeys = append(bucketKeys, ts)
		buckets[ts] = &bucketAcc{ts: ts}
	}

	stats := &OverviewStats{
		WindowMinutes: windowMinutes,
		TotalRequests: int64(len(rows)),
	}

	var (
		allTTFTs      []float64
		totalOutTok   int64
		totalGenSec   float64
		cacheHitCount int64
		hedgedCount   int64
		hedgeWonCount int64
	)

	for _, r := range rows {
		isErr := r.StatusCode >= 400 || r.ErrorClass != ""
		if isErr {
			stats.ErrorCount++
		} else {
			stats.SuccessCount++
		}

		isCacheHit := r.CacheAffinityHit || r.CacheReadTokens > 0
		if isCacheHit {
			cacheHitCount++
		}
		if r.Hedged {
			hedgedCount++
			if r.HedgeWon {
				hedgeWonCount++
			}
		}
		if r.TTFTMs > 0 {
			allTTFTs = append(allTTFTs, float64(r.TTFTMs))
		}
		if !isErr && r.OutputTokens > 0 && r.TotalMs > r.TTFTMs {
			totalOutTok += r.OutputTokens
			totalGenSec += float64(r.TotalMs-r.TTFTMs) / 1000.0
		}

		bts := r.CreatedAt.UTC().Truncate(bucketDur)
		acc, ok := buckets[bts]
		if !ok {
			acc = &bucketAcc{ts: bts}
			buckets[bts] = acc
			bucketKeys = append(bucketKeys, bts)
		}
		acc.requests++
		if isErr {
			acc.errors++
		}
		if isCacheHit {
			acc.cacheHits++
		}
		if r.TTFTMs > 0 {
			acc.ttfts = append(acc.ttfts, float64(r.TTFTMs))
		}
	}

	if stats.TotalRequests > 0 {
		stats.SuccessRate = float64(stats.SuccessCount) / float64(stats.TotalRequests)
		stats.CacheHitRate = float64(cacheHitCount) / float64(stats.TotalRequests)
		stats.HedgeRate = float64(hedgedCount) / float64(stats.TotalRequests)
	}
	if hedgedCount > 0 {
		stats.HedgeWinRate = float64(hedgeWonCount) / float64(hedgedCount)
	}
	if totalGenSec > 0 {
		stats.AvgTPS = float64(totalOutTok) / totalGenSec
	}

	sort.Float64s(allTTFTs)
	stats.TTFTP50Ms = sortedPercentile(allTTFTs, 0.50)
	stats.TTFTP95Ms = sortedPercentile(allTTFTs, 0.95)

	sort.Slice(bucketKeys, func(i, j int) bool { return bucketKeys[i].Before(bucketKeys[j]) })
	stats.Series = make([]TelemetryBucket, 0, len(bucketKeys))
	for _, ts := range bucketKeys {
		acc := buckets[ts]
		sort.Float64s(acc.ttfts)
		var bCacheRate float64
		if acc.requests > 0 {
			bCacheRate = float64(acc.cacheHits) / float64(acc.requests)
		}
		stats.Series = append(stats.Series, TelemetryBucket{
			Timestamp:    acc.ts,
			Requests:     acc.requests,
			Errors:       acc.errors,
			TTFTP50Ms:    sortedPercentile(acc.ttfts, 0.50),
			TTFTP95Ms:    sortedPercentile(acc.ttfts, 0.95),
			CacheHitRate: bCacheRate,
		})
	}

	return stats, nil
}

// -----------------------------------------------------------------------------
// ErrorRules CRUD

func chooseBucketDuration(windowMinutes int) time.Duration {
	switch {
	case windowMinutes <= 15:
		return time.Minute
	case windowMinutes <= 60:
		return 5 * time.Minute
	case windowMinutes <= 360:
		return 15 * time.Minute
	default:
		return 60 * time.Minute
	}
}

func sortedPercentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 || p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[n-1]
	}
	pos := p * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}
