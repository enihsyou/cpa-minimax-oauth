package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

type quotaTransport func(*http.Request) (*http.Response, error)

func (f quotaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAccountQuota(t *testing.T) {
	showCredits.Store(true)
	t.Cleanup(func() { showCredits.Store(false) })
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	complete := fmt.Sprintf(`{"total_count":2,"details":[{"remaining_amount":"0","granted_amount":"20","consumed_amount":"20","expire_at_ms":1},{"remaining_amount":"40.25","granted_amount":"50","consumed_amount":"9.75","expire_at_ms":%d}]}`, time.Now().Add(time.Hour).UnixMilli())
	const partial = `{"total_count":21,"details":[]}`
	const mplan = `{"data":{"has_token_plan":true,"subscription_type":"mplan","token_plan_tier":"Build","op_group_id":"other","token_plan_expires_at":1893456000000,"tp_remains":500,"op_credit_summary":{"total_remaining_amount":"40.25","free_remaining_amount":"0","purchased_remaining_amount":40.25}}}`
	const token = `{"has_token_plan":true,"subscription_type":"token_plan","token_plan_tier":"Max"}`
	const failed = `{"statusInfo":{"code":1},"message":"private"}`
	const windows = `{"model_remains":[{"model_name":"video","current_interval_remaining_percent":1},{"model_name":"general","current_interval_remaining_percent":99,"current_weekly_remaining_percent":81,"remains_time":3600000,"weekly_remains_time":86400000}]}`
	const unsubscribed = `{"has_token_plan":false}`
	for _, tc := range []struct {
		name, member, credits, remains, wantPlan string
		wantCredits, wantErr                     bool
	}{
		{"both", mplan, complete, windows, "M Plan Build", true, false},
		{"optional queries failed", token, partial, windows, "Token Plan Max", false, false},
		{"unsubscribed", unsubscribed, complete, "", "", true, false},
		{"unsubscribed without credits", unsubscribed, failed, "", "", false, false},
		{"membership failure", failed, complete, "", "", false, true},
		{"both failed", failed, failed, "", "", false, true},
		{"remains failure", mplan, complete, failed, "", false, true},
		{"missing shared quota", mplan, failed, `{"model_remains":[]}`, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpClient = &http.Client{Transport: quotaTransport(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Authorization") != "Bearer test-access" {
					t.Error("missing OAuth header")
				}
				var body string
				switch req.URL.Path {
				case "/v1/api/user/info":
					if req.URL.Query().Get("user_id") != "0" {
						t.Error("used storage UID")
					}
					body = `{"data":{"userInfo":{"realUserID":"personal-user"}}}`
				case "/matrix/api/v1/user/get_user_extra_info":
					if req.URL.Query().Get("user_id") != "personal-user" || req.Header.Get("yy") == "" {
						t.Error("missing real identity or signature")
					}
					body = `{"workspaces":[{"workspace_type":1,"workspace_id":"team"},{"workspace_type":0,"workspace_id":123,"op_group_id":"personal-group"}]}`
				case "/matrix/api/v1/commerce/get_membership_info":
					raw, _ := io.ReadAll(req.Body)
					if string(raw) != `{"workspace_id":123}` {
						t.Errorf("wrong workspace: %s", raw)
					}
					body = tc.member
				case "/v1/api/openplatform/coding_plan/remains":
					if req.Header.Get("X-Group-Id") != "personal-group" || req.URL.Host != "platform.minimax.io" || req.URL.Query().Get("business") != "Agent" {
						t.Error("wrong quota scope")
					}
					body = tc.remains
				case "/minimax-cloud/api/v1/credit/details":
					if req.URL.Query().Get("page_size") != "100" {
						t.Error("wrong page size")
					}
					body = tc.credits
				case "/backend/account/reset_card/list":
					body = failed
				default:
					return nil, fmt.Errorf("unexpected request %s", req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			st := storage{Region: "global", UID: "storage-user", AccessToken: "test-access"}
			showCredits.Store(false)
			_, err := fetchQuota(t.Context(), st)
			showCredits.Store(true)
			if (err != nil) != tc.wantErr {
				t.Fatalf("credits disabled: unexpected error: %v", err)
			}
			if tc.name == "both" {
				compact, err := fetchQuota(context.Background(), st)
				if err != nil || len(compact.Summary) != 1 || compact.Summary[0].Key != "credits_paid" || compact.Summary[0].Value != 40.25 || len(compact.Groups) != 1 {
					t.Fatalf("compact quota: %+v %v", compact, err)
				}
				tc.credits = partial
				fallback, err := fetchQuota(context.Background(), st)
				if err != nil || len(fallback.Summary) != 1 || fallback.Summary[0].Key != "credits_paid" {
					t.Fatalf("missing balance without credit bar: %+v %v", fallback, err)
				}
				tc.member = `{"op_credit_summary":{"total_remaining_amount":0,"free_remaining_amount":0,"purchased_remaining_amount":0}}`
				empty, err := fetchQuota(context.Background(), st)
				if err != nil || len(empty.Summary) != 0 || len(empty.Groups) != 0 {
					t.Fatalf("zero balances: %+v %v", empty, err)
				}
				tc.member = mplan
				tc.credits = complete
				showCreditDetails.Store(true)
				details, err := fetchQuota(context.Background(), st)
				showCreditDetails.Store(false)
				if err != nil || len(details.Groups) != 1 || len(details.Summary) != 3 ||
					details.Summary[0].Key != "credits_consumed" || details.Summary[1].Key != "credits_granted" || details.Summary[2].Key != "credits_paid" {
					t.Fatalf("details without bar: %+v %v", details, err)
				}
			}
			if tc.name == "unsubscribed" {
				balance, err := fetchQuota(context.Background(), st)
				if err != nil || len(balance.Groups) != 0 || len(balance.Summary) != 1 || balance.Summary[0].Key != "credits" || balance.Summary[0].Value != 40.25 {
					t.Fatalf("missing total when categories unavailable: %+v %v", balance, err)
				}
			}
			cfg, _ := json.Marshal(map[string][]byte{"config_yaml": []byte("show-credits: true\nshow-credit-bar: true\nshow-credit-details: true\nauto-checkin: false")})
			if err := configurePlugin(cfg); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				showCreditDetails.Store(false)
				showCreditBar.Store(false)
			})
			got, err := fetchQuota(context.Background(), st)
			raw, _ := json.Marshal(got)
			for _, v := range []string{"test-access", "personal-", "private"} {
				if strings.Contains(string(raw)+fmt.Sprint(err), v) {
					t.Fatal("quota leaked sensitive data")
				}
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr {
				return
			}
			if tc.wantPlan != "" {
				if got.Subscription == nil || got.Subscription.Plan != tc.wantPlan || len(got.Groups) == 0 {
					t.Fatalf("plan: %s", raw)
				}
				b := got.Groups[0].Buckets
				if len(b) != 2 || b[0].Window != "5h" || b[0].RemainingFraction != .99 || b[1].Window != "weekly" || b[1].RemainingFraction != .81 {
					t.Fatalf("windows: %s", raw)
				}
				if strings.Contains(b[1].Description, "套餐到期 2030-01-01") != (tc.name == "both") {
					t.Fatalf("unexpected expiry: %s", raw)
				}
				for i, d := range []time.Duration{time.Hour, 24 * time.Hour} {
					reset, e := time.Parse(time.RFC3339, b[i].ResetTime)
					if e != nil || (time.Until(reset)-d).Abs() > 2*time.Second {
						t.Errorf("wrong reset %v", reset)
					}
				}
			} else if got.Subscription != nil {
				t.Fatal("invented subscription")
			}
			if tc.name == "both" {
				if len(got.Summary) != 5 || got.Summary[0].Key != "credits_consumed" || got.Summary[1].Key != "credits_granted" ||
					got.Summary[2].Key != "credits_expiring_7d" || got.Summary[3].Key != "credits_free" || got.Summary[3].Value != 0 || got.Summary[4].Value != 40.25 {
					t.Fatalf("missing credit metrics: %s", raw)
				}
				// 余额只在积分条里，批次和 tp_remains 不再展示。
				for _, m := range got.Summary {
					if m.Key == "credits" || m.Key == "credit_batches" || m.Key == "tp_remains" {
						t.Fatalf("unexpected metric %s: %s", m.Key, raw)
					}
				}
			}
			if tc.wantCredits {
				if len(got.Summary) == 0 || len(got.Groups) == 0 {
					t.Fatalf("credits: %s", raw)
				}
				// 余额由积分条展示，摘要不再重复列出。
				bar := got.Groups[len(got.Groups)-1].Buckets[0]
				if bar.RemainingFraction != .805 || !strings.Contains(bar.Description, "40.25 积分") {
					t.Fatalf("credits: %s", raw)
				}
			} else if len(got.Summary) > 0 {
				t.Fatal("reported partial credits")
			}
		})
	}
}

func TestPlanBuckets(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		fraction float64
		desc     string
	}{
		{`{"current_interval_remaining_percent":0}`, 0, "剩余 0%"},
		{`{"current_weekly_status":3}`, 1, "不限量"},
		{`{"current_interval_total_count":10,"current_interval_usage_count":2}`, .2, "剩余 20%"},
		{`{"current_interval_remaining_percent":101,"current_weekly_remaining_percent":null}`, 0, ""},
	} {
		var model map[string]any
		if err := json.Unmarshal([]byte(tc.raw), &model); err != nil {
			t.Fatal(err)
		}
		got := planBuckets(model, time.Time{})
		if tc.desc == "" && len(got) == 0 {
			continue
		}
		if len(got) != 1 || got[0].RemainingFraction != tc.fraction || got[0].Description != tc.desc || got[0].ResetTime != "" {
			t.Errorf("%s: %+v", tc.raw, got)
		}
	}
}

func TestExhaustedIntervalKeepsWeeklyQuota(t *testing.T) {
	b := planBuckets(map[string]any{
		"current_interval_remaining_percent": 0.0,
		"current_weekly_remaining_percent":   64.0,
	}, time.Time{})
	if len(b) != 2 || b[0].RemainingFraction != 0 || b[1].Window != "weekly" || b[1].RemainingFraction != .64 {
		t.Fatalf("windows: %+v", b)
	}
}

func TestResetCardsDisplay(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })

	// 不提供核销入口，describe 不得声明 supports_reset。
	descRaw, err := handleMethod(methodQuotaDescribe, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(descRaw), "supports_reset") {
		t.Fatalf("unexpected supports_reset: %s", descRaw)
	}

	soon := time.Now().Add(24 * time.Hour).UnixMilli()
	later := time.Now().Add(72 * time.Hour).UnixMilli()
	expired := time.Now().Add(-time.Hour).UnixMilli()

	listBody := fmt.Sprintf(`{
		"cards":[
			{"card_id":"c-expired","source_type":"ACTIVITY","out_biz_no":"biz-expired","expire_time":%d},
			{"card_id":"c-later","source_type":"ACTIVITY","out_biz_no":"biz-later","expire_time":%d},
			{"card_id":"c-soon","source_type":"CHECKIN","out_biz_no":"biz-soon","expire_time":%d}
		],
		"total":3,
		"base_resp":{"status_code":0}
	}`, expired, later, soon)

	httpClient = &http.Client{Transport: quotaTransport(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/v1/api/user/info":
			body = `{"data":{"userInfo":{"realUserID":"u1"}}}`
		case "/matrix/api/v1/user/get_user_extra_info":
			body = `{"workspaces":[{"workspace_type":0,"workspace_id":1,"op_group_id":"g1"}]}`
		case "/matrix/api/v1/commerce/get_membership_info":
			body = `{"data":{"has_token_plan":true,"subscription_type":"mplan","token_plan_tier":"Build"}}`
		case "/v1/api/openplatform/coding_plan/remains":
			body = `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":50,"current_weekly_remaining_percent":10}]}`
		case "/minimax-cloud/api/v1/credit/details":
			body = `{"total_count":0,"details":[]}`
		case "/backend/account/reset_card/list":
			if req.URL.Query().Get("page") != "1" || req.URL.Query().Get("size") != "20" || req.Header.Get("X-Group-Id") != "g1" {
				t.Errorf("wrong reset_card/list request: %s group=%s", req.URL.RawQuery, req.Header.Get("X-Group-Id"))
			}
			body = listBody
		default:
			return nil, fmt.Errorf("unexpected request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}

	st := storage{Region: "cn", AccessToken: "tok"}
	got, err := fetchQuota(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	wantLabel := "可用重置卡（最早到期 " + time.UnixMilli(soon).In(beijing).Format("2006-01-02 15:04") + "）"
	foundSummary := false
	for _, m := range got.Summary {
		if m.Key == "reset_cards" && m.Value == 2 && m.Label == wantLabel {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("missing reset card count and expiry: summary=%+v", got.Summary)
	}
	// 只展示张数和到期时间，不生成额度条。
	for _, g := range got.Groups {
		if g.DisplayName == "重置卡" {
			t.Fatalf("unexpected reset card quota bar: %+v", got.Groups)
		}
	}

}

func TestClampQuotaFraction(t *testing.T) {
	for _, tc := range []struct {
		rem, total, want float64
	}{
		{0, 100, 0},
		{-5, 100, 0},
		{10, 0, 0},
		{100, 100, 1},
		{120, 100, 1},
		{99.9, 100, 0.999},
		{0.1, 100, 0.001},
		{40.25, 50, 0.805},
	} {
		if got := clampQuotaFraction(tc.rem, tc.total); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("clampQuotaFraction(%v, %v) = %v, want %v", tc.rem, tc.total, got, tc.want)
		}
	}
}

func TestCreditExpiryIsNotReset(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })

	// 2030-01-01T16:30:00Z == 2030-01-02 00:30 UTC+8，跨零点校验时区一致性。
	expireAt := time.Date(2030, 1, 1, 16, 30, 0, 0, time.UTC)
	httpClient = &http.Client{Transport: quotaTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/minimax-cloud/api/v1/credit/details":
			body := fmt.Sprintf(`{"total_count":1,"details":[{"remaining_amount":"99.9","granted_amount":"100","consumed_amount":"0.1","expire_at_ms":%d}]}`, expireAt.UnixMilli())
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		default:
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	})}
	q, err := fetchCredits(t.Context(), storage{Region: "cn", AccessToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	var got quotaFetchResponse
	appendCreditQuota(&got, q, true, false)
	if len(got.Groups) != 1 || len(got.Groups[0].Buckets) != 1 {
		t.Fatalf("unexpected quota: %+v", got)
	}
	b := got.Groups[0].Buckets[0]
	if math.Abs(b.RemainingFraction-0.999) > 1e-12 {
		t.Fatalf("expected fraction 0.999, got %v", b.RemainingFraction)
	}
	if b.ResetTime != "" {
		t.Fatalf("expected no ResetTime, got %q", b.ResetTime)
	}
	if !strings.Contains(b.Description, "最早到期 2030-01-02 00:30") {
		t.Fatalf("expected UTC+8 NextExpire in description, got %q", b.Description)
	}
}

func TestPlanFractionPrecision(t *testing.T) {
	buckets := planBuckets(map[string]any{"current_interval_remaining_percent": 0.1, "current_weekly_remaining_percent": 99.9}, time.Now())
	if len(buckets) != 2 || math.Abs(buckets[0].RemainingFraction-0.001) > 1e-12 || math.Abs(buckets[1].RemainingFraction-0.999) > 1e-12 {
		t.Fatalf("unexpected plan fractions: %+v", buckets)
	}
}
