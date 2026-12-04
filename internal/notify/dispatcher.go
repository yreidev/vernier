package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	defaultRepeatCooldownMinutes = 360
	maxDigestRows                = 25
)

// SettingsStore abstracts persistence of ServerChan Max settings and delivery telemetry.
type SettingsStore interface {
	GetServerChanMaxSettings(ctx context.Context, envFallbackSendKey string) (*domain.ServerChanMaxSettings, error)
	UpdateServerChanMaxDeliveryState(ctx context.Context, pushID string, pushedAt time.Time, errMsg string) error
}

// BalanceAlertEvent describes one state transition or alertable condition from a balance check.
type BalanceAlertEvent struct {
	UpstreamID      string
	UpstreamName    string
	KeyID           string
	KeyName         string
	PreviousStatus  domain.BalanceStatus
	CurrentStatus   domain.BalanceStatus
	Amount          *float64
	Currency        string
	Unlimited       bool
	LowThreshold    float64
	AutoDisabled    bool
	KeyStillEnabled bool
	Error           string
	CheckedAt       time.Time
}

type sentRecord struct {
	status domain.BalanceStatus
	sentAt time.Time
}

// Dispatcher handles dedup, cooldown, digest aggregation, and SCMax delivery for balance alerts.
type Dispatcher struct {
	store      SettingsStore
	envSendKey string
	hmacSecret []byte
	httpClient *http.Client
	eventSink  func(domain.SystemEvent)
	nowFn      func() time.Time

	mu            sync.Mutex
	cooldownUntil time.Time
	sentHistory   map[string]sentRecord
}

// NewDispatcher creates a SCMax notification dispatcher.
func NewDispatcher(
	store SettingsStore,
	envFallbackSendKey string,
	hmacSecret []byte,
	eventSink func(domain.SystemEvent),
) *Dispatcher {
	return &Dispatcher{
		store:       store,
		envSendKey:  strings.TrimSpace(envFallbackSendKey),
		hmacSecret:  append([]byte(nil), hmacSecret...),
		httpClient:  &http.Client{Timeout: defaultSendTimeout},
		eventSink:   eventSink,
		nowFn:       time.Now,
		sentHistory: make(map[string]sentRecord),
	}
}

func (d *Dispatcher) now() time.Time {
	if d != nil && d.nowFn != nil {
		return d.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (d *Dispatcher) recordEvent(ev domain.SystemEvent) {
	if d != nil && d.eventSink != nil {
		d.eventSink(ev)
	}
}

func (d *Dispatcher) checkAndApplyCooldown(now time.Time) (time.Time, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.cooldownUntil.IsZero() && now.Before(d.cooldownUntil) {
		return d.cooldownUntil, true
	}
	return time.Time{}, false
}

func (d *Dispatcher) setCooldownIf429(now time.Time, err error) {
	var se *SendError
	if errors.As(err, &se) && se.RetryAfter > 0 {
		until := now.Add(se.RetryAfter)
		d.mu.Lock()
		if until.After(d.cooldownUntil) {
			d.cooldownUntil = until
		}
		d.mu.Unlock()
	}
}

// SendTest transmits a one-click test notification (bypassing dedup, still honoring 429 cooldown).
func (d *Dispatcher) SendTest(ctx context.Context) (*SendResult, error) {
	if d == nil || d.store == nil {
		return nil, errors.New("serverchan_max: dispatcher not configured")
	}
	now := d.now()
	if until, blocked := d.checkAndApplyCooldown(now); blocked {
		waitSec := int(until.Sub(now).Seconds())
		if waitSec < 1 {
			waitSec = 1
		}
		return nil, fmt.Errorf("serverchan_max 限流冷却中，请 %d 秒后重试", waitSec)
	}

	settings, err := d.store.GetServerChanMaxSettings(ctx, d.envSendKey)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(settings.SendKeyPlain) == "" {
		return nil, errors.New("未配置 Server酱 Max SendKey")
	}

	client, err := NewClient(settings.SendKeyPlain, settings.Endpoint, d.httpClient)
	if err != nil {
		return nil, err
	}

	var b strings.Builder
	b.WriteString("### Vernier 游标网关 · 测试推送成功\n\n")
	b.WriteString("- 推送时间：`")
	b.WriteString(now.In(domain.TaipeiLocation).Format("2006-01-02 15:04:05"))
	b.WriteString(" (UTC+8)`\n")
	b.WriteString("- 专属入口：`")
	b.WriteString(client.baseURL)
	b.WriteString("`\n")
	if len(settings.Tags) > 0 {
		b.WriteString("- 自定义标签：`")
		b.WriteString(strings.Join(settings.Tags, " | "))
		b.WriteString("`\n")
	}

	var links []LinkItem
	var btns []ActionButton
	if _, ok := domain.IsPublicHTTPSURL(settings.ConsoleURL); ok {
		links = append(links, LinkItem{
			Label: "打开上游渠道面板",
			URL:   strings.TrimRight(settings.ConsoleURL, "/") + "/upstreams",
		})
		if settings.ActionMotionEnabled && len(d.hmacSecret) > 0 {
			if btn, btnOK := BuildActionButton(settings.ConsoleURL, d.hmacSecret, ActionButtonOptions{
				Label:       "立即复检全部余额",
				ConfirmText: "立即复检 Vernier 全部上游余额？",
				Style:       "primary",
				Icon:        "zap",
				Action:      ActionRecheckBalances,
				Now:         now,
			}); btnOK {
				btns = append(btns, btn)
			}
		}
	}

	tags := append([]string{"Vernier", "测试"}, settings.Tags...)
	res, sendErr := client.Send(ctx, Message{
		Title:         "Vernier 测试推送",
		Short:         "Server酱 Max 通道连接验证成功",
		Body:          b.String(),
		Tags:          tags,
		Links:         links,
		ActionButtons: btns,
	})
	if sendErr != nil {
		d.setCooldownIf429(now, sendErr)
		_ = d.store.UpdateServerChanMaxDeliveryState(ctx, "", now, sendErr.Error())
		d.recordEvent(domain.SystemEvent{
			Level:    "error",
			Category: "notify",
			Source:   "serverchan_max",
			Message:  "Server酱 Max 测试推送失败",
			Detail:   sendErr.Error(),
		})
		return nil, sendErr
	}

	_ = d.store.UpdateServerChanMaxDeliveryState(ctx, res.PushID, now, "")
	d.recordEvent(domain.SystemEvent{
		Level:    "info",
		Category: "notify",
		Source:   "serverchan_max",
		Message:  fmt.Sprintf("Server酱 Max 测试推送已受理 (pushid=%s)", res.PushID),
	})
	return res, nil
}

// NotifyBalanceEvents filters, deduplicates, and batches balance alert events into one SCMax digest.
func (d *Dispatcher) NotifyBalanceEvents(ctx context.Context, events []BalanceAlertEvent) {
	if d == nil || d.store == nil || len(events) == 0 {
		return
	}
	settings, err := d.store.GetServerChanMaxSettings(ctx, d.envSendKey)
	if err != nil || settings == nil || !settings.Enabled || strings.TrimSpace(settings.SendKeyPlain) == "" {
		return
	}

	now := d.now()
	if until, blocked := d.checkAndApplyCooldown(now); blocked {
		d.recordEvent(domain.SystemEvent{
			Level:    "warn",
			Category: "notify",
			Source:   "serverchan_max",
			Message:  "Server酱 Max 触发 429 冷却期，已暂缓本次余额通知",
			Detail:   fmt.Sprintf("cooldown_until=%s", until.In(domain.TaipeiLocation).Format(time.RFC3339)),
		})
		return
	}

	cooldownMin := settings.RepeatCooldownMinutes
	if cooldownMin <= 0 {
		cooldownMin = defaultRepeatCooldownMinutes
	}
	cooldownDur := time.Duration(cooldownMin) * time.Minute

	eligible := d.filterEligibleEvents(events, settings, cooldownDur, now)
	if len(eligible) == 0 {
		return
	}

	client, err := NewClient(settings.SendKeyPlain, settings.Endpoint, d.httpClient)
	if err != nil {
		_ = d.store.UpdateServerChanMaxDeliveryState(ctx, "", now, err.Error())
		return
	}

	msg := d.buildBalanceDigestMessage(eligible, settings, now)
	res, sendErr := client.Send(ctx, msg)
	if sendErr != nil {
		d.setCooldownIf429(now, sendErr)
		_ = d.store.UpdateServerChanMaxDeliveryState(ctx, "", now, sendErr.Error())
		d.recordEvent(domain.SystemEvent{
			Level:    "error",
			Category: "notify",
			Source:   "serverchan_max",
			Message:  "余额变更推送失败",
			Detail:   sendErr.Error(),
		})
		return
	}

	d.markEventsSent(eligible, now)
	_ = d.store.UpdateServerChanMaxDeliveryState(ctx, res.PushID, now, "")
	d.recordEvent(domain.SystemEvent{
		Level:    "info",
		Category: "notify",
		Source:   "serverchan_max",
		Message:  fmt.Sprintf("已通过 Server酱 Max 推送 %d 项余额通知 (pushid=%s)", len(eligible), res.PushID),
	})
}

func (d *Dispatcher) filterEligibleEvents(
	events []BalanceAlertEvent,
	settings *domain.ServerChanMaxSettings,
	cooldownDur time.Duration,
	now time.Time,
) []BalanceAlertEvent {
	d.mu.Lock()
	defer d.mu.Unlock()

	var out []BalanceAlertEvent
	for _, ev := range events {
		if !matchesSubscription(ev, settings) {
			continue
		}
		dedupKey := ev.KeyID
		if dedupKey == "" {
			dedupKey = ev.UpstreamID
		}
		if prev, seen := d.sentHistory[dedupKey]; seen {
			if prev.status == ev.CurrentStatus && now.Sub(prev.sentAt) < cooldownDur {
				continue
			}
		}
		out = append(out, ev)
	}
	return out
}

func (d *Dispatcher) markEventsSent(events []BalanceAlertEvent, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, ev := range events {
		dedupKey := ev.KeyID
		if dedupKey == "" {
			dedupKey = ev.UpstreamID
		}
		if ev.CurrentStatus == domain.BalanceStatusOK || ev.CurrentStatus == domain.BalanceStatusUnlimited {
			delete(d.sentHistory, dedupKey)
		} else {
			d.sentHistory[dedupKey] = sentRecord{status: ev.CurrentStatus, sentAt: now}
		}
	}
}

func matchesSubscription(ev BalanceAlertEvent, settings *domain.ServerChanMaxSettings) bool {
	switch ev.CurrentStatus {
	case domain.BalanceStatusLow:
		return settings.NotifyOnBalanceLow
	case domain.BalanceStatusEmpty:
		return settings.NotifyOnBalanceEmpty
	case domain.BalanceStatusError:
		return settings.NotifyOnBalanceError
	case domain.BalanceStatusOK, domain.BalanceStatusUnlimited:
		wasAlert := ev.PreviousStatus == domain.BalanceStatusLow ||
			ev.PreviousStatus == domain.BalanceStatusEmpty ||
			ev.PreviousStatus == domain.BalanceStatusError
		return wasAlert && settings.NotifyOnBalanceRecovered
	default:
		return false
	}
}

func (d *Dispatcher) buildBalanceDigestMessage(
	events []BalanceAlertEvent,
	settings *domain.ServerChanMaxSettings,
	now time.Time,
) Message {
	var title string
	if len(events) == 1 {
		ev := events[0]
		label := ev.UpstreamName
		if ev.KeyName != "" && ev.KeyName != ev.UpstreamName {
			label += " / " + ev.KeyName
		}
		switch ev.CurrentStatus {
		case domain.BalanceStatusEmpty:
			title = fmt.Sprintf("Vernier 余额耗尽：%s", label)
		case domain.BalanceStatusLow:
			title = fmt.Sprintf("Vernier 余额预警：%s", label)
		case domain.BalanceStatusError:
			title = fmt.Sprintf("Vernier 余额查询异常：%s", label)
		default:
			title = fmt.Sprintf("Vernier 余额已恢复：%s", label)
		}
	} else {
		title = fmt.Sprintf("Vernier 余额监控汇总（%d 项变动）", len(events))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "巡检时间：`%s (UTC+8)`\n\n", now.In(domain.TaipeiLocation).Format("2006-01-02 15:04:05"))
	b.WriteString("| 渠道 | 密钥 | 状态 | 余额 / 阈值 | 说明 |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")

	limit := len(events)
	if limit > maxDigestRows {
		limit = maxDigestRows
	}
	for i := 0; i < limit; i++ {
		ev := events[i]
		keyLabel := ev.KeyName
		if keyLabel == "" {
			keyLabel = "渠道账户"
		}
		amtText := formatEventBalance(ev)
		note := ev.Error
		if ev.AutoDisabled {
			note = "已自动禁用密钥"
		} else if note == "" && ev.LowThreshold > 0 && ev.CurrentStatus == domain.BalanceStatusLow {
			note = fmt.Sprintf("低于阈值 %.2f", ev.LowThreshold)
		}
		if note == "" {
			note = "—"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n",
			escapeTableCell(ev.UpstreamName),
			escapeTableCell(keyLabel),
			statusTextCN(ev.CurrentStatus),
			escapeTableCell(amtText),
			escapeTableCell(domain.TruncateRunes(note, 80)),
		)
	}
	if len(events) > maxDigestRows {
		fmt.Fprintf(&b, "\n> 其余 %d 项请在 Vernier 上游渠道页面查看。\n", len(events)-maxDigestRows)
	}

	var links []LinkItem
	var btns []ActionButton
	if _, ok := domain.IsPublicHTTPSURL(settings.ConsoleURL); ok {
		links = append(links, LinkItem{
			Label: "打开 Vernier 上游渠道",
			URL:   strings.TrimRight(settings.ConsoleURL, "/") + "/upstreams",
		})
		if settings.ActionMotionEnabled && len(d.hmacSecret) > 0 {
			if btn, ok := BuildActionButton(settings.ConsoleURL, d.hmacSecret, ActionButtonOptions{
				Label:       "立即复检全部余额",
				ConfirmText: "确认触发全量上游余额复检？",
				Style:       "primary",
				Icon:        "zap",
				Action:      ActionRecheckBalances,
				Now:         now,
			}); ok {
				btns = append(btns, btn)
			}
			if len(events) == 1 {
				ev := events[0]
				if (ev.CurrentStatus == domain.BalanceStatusEmpty || ev.CurrentStatus == domain.BalanceStatusLow) &&
					ev.KeyID != "" && ev.KeyStillEnabled && !ev.AutoDisabled {
					if btn, ok := BuildActionButton(settings.ConsoleURL, d.hmacSecret, ActionButtonOptions{
						Label:       "停用该上游密钥",
						ConfirmText: "确认停用异常上游密钥？",
						Style:       "danger",
						Icon:        "bell",
						Action:      ActionDisableKey,
						TargetID:    ev.KeyID,
						Now:         now,
					}); ok {
						btns = append(btns, btn)
					}
				}
			}
		}
	}

	tags := []string{"Vernier", "余额监控"}
	hasAlert := false
	for _, ev := range events {
		if ev.CurrentStatus == domain.BalanceStatusEmpty || ev.CurrentStatus == domain.BalanceStatusLow {
			hasAlert = true
			break
		}
	}
	if hasAlert {
		tags = append(tags, "余额告警")
	}
	tags = append(tags, settings.Tags...)

	return Message{
		Title:         title,
		Body:          b.String(),
		Tags:          tags,
		Links:         links,
		ActionButtons: btns,
	}
}

func formatEventBalance(ev BalanceAlertEvent) string {
	if ev.Unlimited {
		return "无限额"
	}
	if ev.Amount == nil {
		return "—"
	}
	cur := strings.ToUpper(strings.TrimSpace(ev.Currency))
	switch cur {
	case "", "USD":
		return fmt.Sprintf("$%.2f", *ev.Amount)
	case "CNY":
		return fmt.Sprintf("¥%.2f", *ev.Amount)
	default:
		return fmt.Sprintf("%.2f %s", *ev.Amount, cur)
	}
}

func statusTextCN(st domain.BalanceStatus) string {
	switch st {
	case domain.BalanceStatusEmpty:
		return "余额耗尽"
	case domain.BalanceStatusLow:
		return "低余额预警"
	case domain.BalanceStatusError:
		return "查询异常"
	case domain.BalanceStatusUnlimited:
		return "已恢复(无限额)"
	case domain.BalanceStatusOK:
		return "已恢复正常"
	default:
		return string(st)
	}
}

func escapeTableCell(s string) string {
	return strings.NewReplacer("|", `\|`, "\r", " ", "\n", " ").Replace(strings.TrimSpace(s))
}
