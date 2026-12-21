package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------- quota

var showCreditDetails atomic.Bool
var weeklyCooldown atomic.Bool
var weeklyResets sync.Map // CPA AuthID -> time.Time

func weeklyLimitError(authID string) *envelopeError {
	if !weeklyCooldown.Load() {
		return nil
	}
	reset, ok := weeklyResets.Load(authID)
	if !ok {
		return nil
	}
	seconds := int(math.Ceil(time.Until(reset.(time.Time)).Seconds()))
	if seconds <= 0 {
		weeklyResets.CompareAndDelete(authID, reset)
		return nil
	}
	// 不设置 credential_scoped，CPA 只冷却当前请求的模型。
	return &envelopeError{
		Code: "force_cooldown", HTTPStatus: http.StatusTooManyRequests,
		RetryAfterSeconds: seconds,
		Message:           "MiniMax weekly quota exhausted; cooldown-on-weekly-limit is enabled",
	}
}

type quotaDescribeResponse struct {
	SupportedProviders []string `json:"supported_providers,omitempty"`
	DisplayName        string   `json:"display_name,omitempty"`
	SupportsReset      bool     `json:"supports_reset,omitempty"`
}

type quotaFetchRequest struct {
	AuthIndex   string            `json:"auth_index"`
	AuthID      string            `json:"auth_id"`
	Provider    string            `json:"provider"`
	StorageJSON []byte            `json:"storage_json,omitempty"`
	Metadata    map[string]any    `json:"metadata,omitempty"`
	Attributes  map[string]string `json:"attributes,omitempty"`
}

type quotaMetric struct {
	Key      string  `json:"key"`
	Label    string  `json:"label"`
	Value    float64 `json:"value"`
	Unit     string  `json:"unit,omitempty"`
	Format   string  `json:"format,omitempty"`
	Currency string  `json:"currency,omitempty"`
}

type quotaBucket struct {
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime,omitempty"`
	Description       string  `json:"description,omitempty"`
}

type quotaGroup struct {
	DisplayName string        `json:"displayName,omitempty"`
	Buckets     []quotaBucket `json:"buckets,omitempty"`
}

type quotaSubscription struct {
	Plan     string `json:"plan,omitempty"`
	TierName string `json:"tierName,omitempty"`
	TierID   string `json:"tierId,omitempty"`
}

type quotaFetchResponse struct {
	weeklyReset   time.Time
	weeklyChecked bool
	resetCards    []resetCard
	Subscription  *quotaSubscription `json:"subscription,omitempty"`
	Summary       []quotaMetric      `json:"summary,omitempty"`
	Groups        []quotaGroup       `json:"groups,omitempty"`
}

type quotaResetResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

func handleQuotaDescribe() (any, error) {
	return quotaDescribeResponse{
		SupportedProviders: []string{providerKey},
		DisplayName:        "MiniMax 额度",
		SupportsReset:      true,
	}, nil
}

func handleQuotaReset(ctx context.Context, request []byte) (any, error) {
	var req quotaFetchRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, err
	}
	st, err := decodeStorage(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var group string
	memberCtx, memberCancel := context.WithTimeout(ctx, 5*time.Second)
	m, memberErr := fetchMembership(memberCtx, st)
	memberCancel()
	if memberErr == nil {
		if !m.Subscribed {
			return quotaResetResponse{Success: false, Message: "当前账号未开通套餐，无法使用重置卡"}, nil
		}
		group = m.Group
	}
	cards, err := fetchResetCards(ctx, st, group, time.Now())
	if err != nil {
		return quotaResetResponse{Success: false, Message: "查询重置卡失败，未消耗卡片"}, nil
	}
	if len(cards) == 0 {
		return quotaResetResponse{Success: false, Message: "当前没有可用的重置卡"}, nil
	}
	outcome, err := useResetCard(ctx, st, group, cards[0])
	if err != nil {
		return quotaResetResponse{Success: false, Message: "重置卡核销请求失败，请先刷新额度确认状态"}, nil
	}
	switch outcome {
	case "SUCCESS", "OK":
		if req.AuthID != "" {
			weeklyResets.Delete(req.AuthID)
		}
		return quotaResetResponse{Success: true, Message: "已使用 1 张重置卡，套餐额度已重置"}, nil
	case "REPLAYED":
		return quotaResetResponse{Success: false, Message: "该重置卡已使用过，未重复重置"}, nil
	case "EXPIRED", "NOT_FOUND":
		return quotaResetResponse{Success: false, Message: "重置卡已过期或不可用，未执行重置"}, nil
	case "LOCK_BUSY":
		return quotaResetResponse{Success: false, Message: "该账号正在执行其他重置，请稍后再试"}, nil
	case "RETRYABLE_FAIL":
		return quotaResetResponse{Success: false, Message: "上游暂时无法完成重置，未消耗卡片"}, nil
	default:
		return quotaResetResponse{Success: false, Message: "上游未返回明确结果，请先刷新额度确认"}, nil
	}
}

func handleQuotaFetch(ctx context.Context, request []byte) (any, error) {
	var req quotaFetchRequest
	if errUnmarshal := json.Unmarshal(request, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	st, errStorage := decodeStorage(req.StorageJSON)
	if errStorage != nil {
		return nil, errStorage
	}
	out, err := fetchQuota(ctx, st)
	if err == nil {
		if metric, group := checkinQuotaView(req.AuthIndex, time.Now()); group != nil {
			if metric != nil {
				out.Summary = append(out.Summary, *metric)
			}
			out.Groups = append(out.Groups, *group)
		}
	}
	if weeklyCooldown.Load() && req.AuthID != "" && err == nil {
		if out.weeklyReset.After(time.Now()) {
			weeklyResets.Store(req.AuthID, out.weeklyReset)
		} else if out.weeklyChecked {
			weeklyResets.Delete(req.AuthID)
		}
	}
	return out, err
}

type creditTotals struct {
	Remaining  float64 `json:"remaining"`
	Consumed   float64 `json:"consumed"`
	Granted    float64 `json:"granted"`
	Batches    int     `json:"batches"`
	Expiring   float64 `json:"expiring_7d"`
	NextExpire string  `json:"next_expire,omitempty"`
}

func fetchCredits(ctx context.Context, st storage) (*creditTotals, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, siteFor(st.Region).cloud+"/credit/details?page_size=100", nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Total   *int `json:"total_count"`
		Details []struct {
			Remaining json.Number `json:"remaining_amount"`
			Granted   json.Number `json:"granted_amount"`
			Consumed  json.Number `json:"consumed_amount"`
			Expire    int64       `json:"expire_at_ms"`
		} `json:"details"`
	}
	if err := readQuotaJSON(req, st, &page); err != nil {
		return nil, err
	}
	if page.Total == nil || *page.Total != len(page.Details) {
		return nil, errors.New("积分明细不完整")
	}
	now := time.Now()
	totals := &creditTotals{Batches: *page.Total}
	var next time.Time
	for _, item := range page.Details {
		left, e1 := item.Remaining.Float64()
		granted, e2 := item.Granted.Float64()
		consumed, e3 := item.Consumed.Float64()
		if e1 != nil || e2 != nil || e3 != nil {
			return nil, errors.New("积分金额缺失")
		}
		exp := time.UnixMilli(item.Expire)
		if item.Expire > 0 && !exp.After(now) {
			continue
		}
		totals.Remaining += left
		totals.Granted += granted
		totals.Consumed += consumed
		if item.Expire > 0 && left > 0 {
			if next.IsZero() || exp.Before(next) {
				next = exp
			}
			if exp.Before(now.Add(7 * 24 * time.Hour)) {
				totals.Expiring += left
			}
		}
	}
	if !next.IsZero() {
		totals.NextExpire = next.Format("2006-01-02 15:04")
	}
	for _, v := range []*float64{&totals.Remaining, &totals.Granted, &totals.Consumed, &totals.Expiring} {
		*v = math.Round(*v*100) / 100
	}
	return totals, nil
}

func fetchQuota(ctx context.Context, st storage) (quotaFetchResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var q *creditTotals
	var creditErr error
	// A slow subscription service must not exhaust the credit request's deadline.
	done := make(chan struct{})
	go func() {
		defer close(done)
		q, creditErr = fetchCredits(ctx, st)
	}()
	out, planErr := fetchPlan(ctx, st)
	<-done
	detailed := showCreditDetails.Load()
	if !detailed {
		// 明细查询失败时没有积分条，保留会员接口给出的余额。
		out.Summary = slices.DeleteFunc(out.Summary, func(m quotaMetric) bool {
			return m.Key == "credits_free" || m.Key == "credits_paid" || m.Key == "tp_remains"
		})
	}
	if creditErr != nil {
		appendResetCardQuota(&out)
		if len(out.Groups) == 0 && len(out.Summary) == 0 && out.Subscription == nil {
			return out, errors.Join(planErr, creditErr)
		}
		return out, nil
	}
	extras := out.Summary
	// 明细完整时按未过期批次计算余额，避免重复展示会员接口的总额。
	if len(extras) > 0 && extras[0].Key == "credits" {
		extras = extras[1:]
	}
	out.Summary = nil
	if detailed {
		out.Summary = []quotaMetric{
			{Key: "credits", Label: "积分余额", Value: q.Remaining, Unit: "credits", Format: "number"},
			{Key: "credits_consumed", Label: "已消耗", Value: q.Consumed, Unit: "credits", Format: "number"},
			{Key: "credits_granted", Label: "累计获得", Value: q.Granted, Unit: "credits", Format: "number"},
			{Key: "credit_batches", Label: "积分批次", Value: float64(q.Batches), Format: "number"},
		}
	}
	if q.Expiring > 0 {
		out.Summary = append(out.Summary, quotaMetric{Key: "credits_expiring_7d", Label: "7 天内过期", Value: q.Expiring, Unit: "credits", Format: "number"})
	}
	out.Summary = append(out.Summary, extras...)
	bucket := quotaBucket{Window: "余额", Description: strconv.FormatFloat(q.Remaining, 'f', -1, 64) + " 积分"}
	if q.Granted > 0 {
		bucket.RemainingFraction = q.Remaining / q.Granted
	}
	if q.NextExpire != "" {
		bucket.Description += "，最近到期 " + q.NextExpire
	}
	out.Groups = append(out.Groups, quotaGroup{DisplayName: "积分", Buckets: []quotaBucket{bucket}})
	appendResetCardQuota(&out)
	return out, nil
}

func appendResetCardQuota(out *quotaFetchResponse) {
	if len(out.resetCards) == 0 {
		return
	}
	exp := time.UnixMilli(out.resetCards[0].ExpireTime)
	out.Summary = append(out.Summary, quotaMetric{
		Key: "reset_cards", Label: "可用重置卡", Value: float64(len(out.resetCards)), Unit: "张", Format: "number",
	})
	out.Groups = append(out.Groups, quotaGroup{
		DisplayName: "重置卡",
		Buckets: []quotaBucket{{
			Window:            "可用",
			RemainingFraction: 1,
			ResetTime:         exp.UTC().Format(time.RFC3339),
			Description:       fmt.Sprintf("可用 %d 张，最早到期 %s", len(out.resetCards), exp.In(beijing).Format("2006-01-02 15:04")),
		}},
	})
}
