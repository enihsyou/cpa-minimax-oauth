package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------- quota

var showCredits atomic.Bool
var showCreditBar atomic.Bool
var showCreditDetails atomic.Bool

type quotaDescribeResponse struct {
	SupportedProviders []string `json:"supported_providers,omitempty"`
	DisplayName        string   `json:"display_name,omitempty"`
}

type quotaFetchRequest struct {
	AuthIndex   string            `json:"auth_index"`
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
	resetCards   []resetCard
	Subscription *quotaSubscription `json:"subscription,omitempty"`
	Summary      []quotaMetric      `json:"summary,omitempty"`
	Groups       []quotaGroup       `json:"groups,omitempty"`
}

func handleQuotaDescribe() (any, error) {
	return quotaDescribeResponse{
		SupportedProviders: []string{providerKey},
		DisplayName:        "MiniMax 额度",
	}, nil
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
		if metric := checkinQuotaMetric(req.AuthIndex, time.Now()); metric != nil {
			out.Summary = append(out.Summary, *metric)
		}
	}
	return out, err
}

type creditTotals struct {
	Remaining  float64 `json:"remaining"`
	Consumed   float64 `json:"consumed"`
	Granted    float64 `json:"granted"`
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
	totals := &creditTotals{}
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
		totals.NextExpire = next.In(beijing).Format("2006-01-02 15:04")
	}
	for _, v := range []*float64{&totals.Remaining, &totals.Granted, &totals.Consumed, &totals.Expiring} {
		*v = math.Round(*v*100) / 100
	}
	return totals, nil
}

func fetchQuota(ctx context.Context, st storage) (quotaFetchResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if !showCredits.Load() {
		out, err := fetchPlan(ctx, st, false)
		appendResetCardQuota(&out)
		return out, err
	}

	var q *creditTotals
	var creditErr error
	// A slow subscription service must not exhaust the credit request's deadline.
	done := make(chan struct{})
	go func() {
		defer close(done)
		q, creditErr = fetchCredits(ctx, st)
	}()
	out, planErr := fetchPlan(ctx, st, true)
	<-done
	bar, detailed := showCreditBar.Load(), showCreditDetails.Load()
	if !bar {
		out.Summary = creditBalances(out.Summary, q)
	} else if !detailed {
		out.Summary = slices.DeleteFunc(out.Summary, func(m quotaMetric) bool {
			return m.Key == "credits_free" || m.Key == "credits_paid"
		})
	}
	if creditErr == nil && (bar || detailed) {
		appendCreditQuota(&out, q, bar, detailed)
	}
	appendResetCardQuota(&out)
	if planErr != nil && creditErr != nil && len(out.Groups) == 0 && len(out.Summary) == 0 && out.Subscription == nil {
		return out, errors.Join(planErr, creditErr)
	}
	return out, nil
}

func creditBalances(metrics []quotaMetric, q *creditTotals) []quotaMetric {
	// 会员接口缺少分类时，批次明细只能提供总余额。
	if len(metrics) == 0 && q != nil && q.Remaining > 0 {
		return []quotaMetric{{Key: "credits", Label: "积分余额", Value: q.Remaining, Unit: "credits", Format: "number"}}
	}
	return slices.DeleteFunc(metrics, func(m quotaMetric) bool {
		return m.Value <= 0 || (m.Key == "credits" && len(metrics) > 1)
	})
}

func appendCreditQuota(out *quotaFetchResponse, q *creditTotals, bar, detailed bool) {
	extras := out.Summary
	if bar && len(extras) > 0 && extras[0].Key == "credits" {
		extras = extras[1:]
	}
	out.Summary = nil
	if detailed {
		out.Summary = []quotaMetric{
			{Key: "credits_consumed", Label: "已消耗", Value: q.Consumed, Unit: "credits", Format: "number"},
			{Key: "credits_granted", Label: "累计获得", Value: q.Granted, Unit: "credits", Format: "number"},
		}
	}
	if bar && q.Expiring > 0 {
		out.Summary = append(out.Summary, quotaMetric{Key: "credits_expiring_7d", Label: "7 天内过期", Value: q.Expiring, Unit: "credits", Format: "number"})
	}
	out.Summary = append(out.Summary, extras...)
	if !bar {
		return
	}
	bucket := quotaBucket{
		Window:            "余额",
		RemainingFraction: clampQuotaFraction(q.Remaining, q.Granted),
		Description:       strconv.FormatFloat(q.Remaining, 'f', -1, 64) + " 积分",
	}
	if q.NextExpire != "" {
		bucket.Description += "，最早到期 " + q.NextExpire
	}
	out.Groups = append(out.Groups, quotaGroup{DisplayName: "积分", Buckets: []quotaBucket{bucket}})
}

func clampQuotaFraction(remaining, total float64) float64 {
	if total <= 0 {
		return 0
	}
	return min(max(remaining/total, 0), 1)
}

// 重置卡只展示可用张数和最早到期时间，不生成额度条。
// 指标值只能是数字，到期时间只能写进标签文字。
func appendResetCardQuota(out *quotaFetchResponse) {
	if len(out.resetCards) == 0 {
		return
	}
	exp := time.UnixMilli(out.resetCards[0].ExpireTime).In(beijing).Format("2006-01-02 15:04")
	out.Summary = append(out.Summary, quotaMetric{
		Key: "reset_cards", Label: "可用重置卡（最早到期 " + exp + "）", Value: float64(len(out.resetCards)), Unit: "张", Format: "number",
	})
}
