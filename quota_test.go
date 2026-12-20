package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type quotaTransport func(*http.Request) (*http.Response, error)

func (f quotaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAccountQuota(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	complete := fmt.Sprintf(`{"total_count":2,"details":[{"remaining_amount":"0","granted_amount":"20","consumed_amount":"20","expire_at_ms":1},{"remaining_amount":"40.25","granted_amount":"50","consumed_amount":"9.75","expire_at_ms":%d}]}`, time.Now().Add(time.Hour).UnixMilli())
	const partial = `{"total_count":21,"details":[]}`
	const mplan = `{"data":{"has_token_plan":true,"subscription_type":"mplan","token_plan_tier":"Build","op_group_id":"other","token_plan_expires_at":1893456000000,"tp_remains":500,"op_credit_summary":{"total_remaining_amount":"40.25","free_remaining_amount":"0","purchased_remaining_amount":40.25}}}`
	const token = `{"has_token_plan":true,"subscription_type":"token_plan","token_plan_tier":"Max"}`
	const failed = `{"statusInfo":{"code":1},"message":"private"}`
	var remains string
	for _, tc := range []struct {
		name, member, credits, wantPlan string
		wantCredits                     bool
	}{
		{"both", mplan, complete, "M Plan Build", true},
		{"truncated credits", token, partial, "Token Plan Max", false},
		{"membership failure", failed, complete, "", true},
		{"both failed", failed, failed, "", false},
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
					if remains != "" {
						body = remains
						break
					}
					body = `{"model_remains":[{"model_name":"video","current_interval_remaining_percent":1},{"model_name":"general","current_interval_remaining_percent":99,"current_weekly_remaining_percent":81,"remains_time":3600000,"weekly_remains_time":86400000}]}`
				case "/minimax-cloud/api/v1/credit/details":
					if req.URL.Query().Get("page_size") != "100" {
						t.Error("wrong page size")
					}
					body = tc.credits
				default:
					return nil, fmt.Errorf("unexpected request %s", req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			st := storage{Region: "global", UID: "storage-user", AccessToken: "test-access"}
			if tc.name == "both" {
				t.Run("weekly cooldown", func(t *testing.T) {
					defer func() { remains = ""; weeklyCooldown.Store(false); weeklyResets.Clear() }()
					request, _ := json.Marshal(quotaFetchRequest{AuthID: "a", StorageJSON: encodeStorage(st)})
					refresh := func(status int) {
						remains = fmt.Sprintf(`{"model_remains":[{"model_name":"general","current_interval_status":2,"current_weekly_status":%d,"current_weekly_remaining_percent":0,"weekly_remains_time":3600000}]}`, status)
						if _, err := handleQuotaFetch(context.Background(), request); err != nil {
							t.Fatal(err)
						}
					}
					refresh(2)
					if weeklyLimitError("a") != nil {
						t.Fatal("enabled by default")
					}
					cfg, _ := json.Marshal(map[string][]byte{"config_yaml": []byte("auto-checkin: false\ncooldown-on-weekly-limit: true")})
					if err := configurePlugin(cfg); err != nil {
						t.Fatal(err)
					}
					refresh(1)
					if weeklyLimitError("a") != nil {
						t.Fatal("rounded percentage or 5h exhaustion triggered cooldown")
					}
					refresh(2)
					if weeklyLimitError("b") != nil {
						t.Fatal("unrelated account cooled")
					}
					for _, method := range []string{methodExecutorExecute, methodExecutorExecuteStream} {
						raw, err := handleMethod(method, []byte(`{"AuthID":"a","Model":"MiniMax-M4"}`))
						var e envelope
						if err != nil || json.Unmarshal(raw, &e) != nil || e.OK || e.Error == nil || e.Error.Code != "force_cooldown" || e.Error.HTTPStatus != 429 || e.Error.RetryAfterSeconds != 3600 || strings.Contains(string(raw), "credential_scoped") {
							t.Fatalf("%s: %s %v", method, raw, err)
						}
					}
					refresh(1)
					if weeklyLimitError("a") != nil {
						t.Fatal("quota recovered")
					}
					weeklyResets.Store("a", time.Now().Add(-time.Second))
					if weeklyLimitError("a") != nil {
						t.Fatal("expired cooldown")
					}
				})
				compact, err := fetchQuota(context.Background(), st)
				if err != nil || len(compact.Summary) != 2 || compact.Summary[0].Key != "credits_expiring_7d" ||
					compact.Summary[1].Key != "token_remaining" || len(compact.Groups) != 2 {
					t.Fatalf("compact quota: %+v %v", compact, err)
				}
				tc.credits = partial
				fallback, err := fetchQuota(context.Background(), st)
				if err != nil || len(fallback.Summary) != 2 || fallback.Summary[0].Key != "credits" {
					t.Fatalf("missing balance without credit bar: %+v %v", fallback, err)
				}
				tc.credits = complete
			}
			cfg, _ := json.Marshal(map[string][]byte{"config_yaml": []byte("show-credit-details: true\nauto-checkin: false")})
			if err := configurePlugin(cfg); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { showCreditDetails.Store(false) })
			got, err := fetchQuota(context.Background(), st)
			raw, _ := json.Marshal(got)
			for _, v := range []string{"test-access", "personal-", "private"} {
				if strings.Contains(string(raw)+fmt.Sprint(err), v) {
					t.Fatal("quota leaked sensitive data")
				}
			}
			if (err != nil) != (tc.wantPlan == "" && !tc.wantCredits) {
				t.Fatalf("unexpected error: %v", err)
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
				if len(got.Summary) != 8 || got.Summary[4].Key != "credits_expiring_7d" ||
					got.Summary[5].Key != "credits_free" || got.Summary[5].Value != 0 || got.Summary[6].Value != 40.25 {
					t.Fatalf("missing credit metrics: %s", raw)
				}
				last := got.Summary[len(got.Summary)-1]
				if last.Key != "token_remaining" || last.Label != "预估 Token 余量" || last.Value != 500 || last.Unit != "" {
					t.Fatalf("expected raw tp_remains after credits: %s", raw)
				}
			}
			if tc.wantCredits {
				if len(got.Summary) == 0 || got.Summary[0].Value != 40.25 || len(got.Groups) == 0 || got.Groups[len(got.Groups)-1].Buckets[0].RemainingFraction != .805 {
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
	if buildAuthData(storage{}).Metadata["disable_cooling"] != true {
		t.Fatal("credential cooling enabled")
	}
}
