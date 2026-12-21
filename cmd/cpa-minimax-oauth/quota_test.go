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
				case "/backend/account/reset_card/list":
					body = `{"cards":[],"total":0,"base_resp":{"status_code":0}}`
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
				if err != nil || len(compact.Summary) != 1 || compact.Summary[0].Key != "credits_expiring_7d" || len(compact.Groups) != 2 {
					t.Fatalf("compact quota: %+v %v", compact, err)
				}
				tc.credits = partial
				fallback, err := fetchQuota(context.Background(), st)
				if err != nil || len(fallback.Summary) != 1 || fallback.Summary[0].Key != "credits" {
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
				if last.Key != "tp_remains" || last.Label != "tp_remains" || last.Value != 500 || last.Unit != "" {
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

func TestResetCardsDisplayAndManualReset(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old; weeklyCooldown.Store(false); weeklyResets.Clear() })

	descRaw, err := handleMethod(methodQuotaDescribe, nil)
	if err != nil {
		t.Fatal(err)
	}
	var descEnv struct {
		OK     bool                  `json:"ok"`
		Result quotaDescribeResponse `json:"result"`
	}
	if err := json.Unmarshal(descRaw, &descEnv); err != nil || !descEnv.OK || !descEnv.Result.SupportsReset {
		t.Fatalf("expected supports_reset=true: %s %v", descRaw, err)
	}

	soon := time.Now().Add(24 * time.Hour).UnixMilli()
	later := time.Now().Add(72 * time.Hour).UnixMilli()
	expired := time.Now().Add(-time.Hour).UnixMilli()

	var useCalls int
	var gotUseBody map[string]string
	useOutcome := "SUCCESS"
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
		case "/backend/account/reset_card/use":
			useCalls++
			raw, _ := io.ReadAll(req.Body)
			_ = json.Unmarshal(raw, &gotUseBody)
			body = fmt.Sprintf(`{"outcome":%q,"base_resp":{"status_code":0}}`, useOutcome)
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
	foundSummary, foundGroup := false, false
	for _, m := range got.Summary {
		if m.Key == "reset_cards" && m.Value == 2 {
			foundSummary = true
		}
	}
	for _, g := range got.Groups {
		if g.DisplayName == "重置卡" && len(g.Buckets) == 1 && strings.Contains(g.Buckets[0].Description, "可用 2 张") {
			foundGroup = true
		}
	}
	if !foundSummary || !foundGroup {
		t.Fatalf("missing reset card quota display: summary=%+v groups=%+v", got.Summary, got.Groups)
	}

	// 成功核销最早到期的一张卡，且只调一次，并清除周冷却缓存。
	weeklyCooldown.Store(true)
	weeklyResets.Store("auth-1", time.Now().Add(time.Hour))
	reqBytes, _ := json.Marshal(quotaFetchRequest{AuthID: "auth-1", StorageJSON: encodeStorage(st)})
	raw, err := handleMethod(methodQuotaReset, reqBytes)
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		OK     bool               `json:"ok"`
		Result quotaResetResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK || !env.Result.Success {
		t.Fatalf("quota.reset failed: %s %v", raw, err)
	}
	if useCalls != 1 || gotUseBody["source_type"] != "CHECKIN" || gotUseBody["out_biz_no"] != "biz-soon" {
		t.Fatalf("wrong reset use call: calls=%d body=%+v", useCalls, gotUseBody)
	}
	if weeklyLimitError("auth-1") != nil {
		t.Fatal("weekly cooldown was not cleared after reset")
	}

	// 非 SUCCESS outcome 不重试且返回 Success=false。
	for _, outcome := range []string{"REPLAYED", "EXPIRED", "LOCK_BUSY", "RETRYABLE_FAIL", "UNKNOWN"} {
		useCalls = 0
		useOutcome = outcome
		res, err := handleQuotaReset(context.Background(), reqBytes)
		if err != nil {
			t.Fatal(err)
		}
		gotRes := res.(quotaResetResponse)
		if gotRes.Success || gotRes.Message == "" || useCalls != 1 {
			t.Fatalf("outcome %s: res=%+v calls=%d", outcome, gotRes, useCalls)
		}
	}

	// 无可用卡时不调用 /use。
	useCalls = 0
	listBody = `{"cards":[],"total":0,"base_resp":{"status_code":0}}`
	res, err := handleQuotaReset(context.Background(), reqBytes)
	if err != nil || res.(quotaResetResponse).Success || useCalls != 0 {
		t.Fatalf("empty cards: %+v %v calls=%d", res, err, useCalls)
	}
}
