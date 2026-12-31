package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAutoCheckinConfig(t *testing.T) {
	defer stopCheckinScheduler()
	for _, tc := range []struct {
		method, config string
		want           bool
	}{
		{methodPluginRegister, "region: cn", true},
		{methodPluginReconfigure, "auto-checkin: false", false},
		{methodPluginReconfigure, "auto-checkin: true", true},
		{methodPluginRegister, "auto-checkin: false", false},
		{methodPluginReconfigure, "", true},
	} {
		req, _ := json.Marshal(map[string][]byte{"config_yaml": []byte(tc.config)})
		if _, err := handleMethod(tc.method, req); err != nil {
			t.Fatal(err)
		}
		if got := schedulerCancel != nil; got != tc.want {
			t.Fatalf("%s %q: got %v, want %v", tc.method, tc.config, got, tc.want)
		}
	}
}

func TestCheckinLifecycle(t *testing.T) {
	t.Cleanup(func() {
		stopCheckinScheduler()
		lifecycle.activate()
	})
	clock, _ := time.Parse("15:04", defaultCheckinTime)
	for _, method := range []string{"plugin.quiesce", "plugin.shutdown"} {
		lifecycle.activate()
		setCheckinScheduler(true, clock)
		done := schedulerDone
		setCheckinScheduler(true, clock)
		if schedulerDone != done {
			t.Fatal("duplicate scheduler")
		}
		if _, err := handleMethod(method, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		default:
			t.Fatal("scheduler still running")
		}
	}
}
func TestClaimResult(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		points    int
	}{
		{`{"data":{"claim_result":1,"points":400}}`, "claimed", 400},
		{`{"data":{"claim_result":2,"points":400}}`, "already", 0},
		{`{"base_resp":{"status_code":42},"data":{"claim_result":1}}`, "failed", 0},
		{`{"data":{"claim_result":3}}`, "failed", 0},
		{`{"data":{}}`, "failed", 0},
		{`{}`, "failed", 0},
	} {
		var out map[string]any
		if err := json.Unmarshal([]byte(tc.raw), &out); err != nil {
			t.Fatal(err)
		}
		if status, points := claimResult(out); status != tc.want || points != tc.points {
			t.Errorf("%s: %s %d", tc.raw, status, points)
		}
	}
}

func TestCheckinTimeReconfigure(t *testing.T) {
	defer stopCheckinScheduler()
	apply := func(config string) error {
		req, _ := json.Marshal(map[string][]byte{"config_yaml": []byte(config)})
		_, err := handleMethod(methodPluginReconfigure, req)
		return err
	}
	if err := apply(""); err != nil || schedulerTime != "01:00" {
		t.Fatal("missing default", err)
	}
	old := schedulerDone
	if err := apply("checkin-time: '08:35'"); err != nil || schedulerTime != "08:35" {
		t.Fatal("time change failed", err)
	}
	select {
	case <-old:
	default:
		t.Fatal("old timer still active")
	}
	current := schedulerDone
	for _, value := range []string{"8:35", "24:00", "10:60", "12:30:00", ""} {
		if apply("checkin-time: '"+value+"'") == nil || schedulerDone != current {
			t.Fatalf("invalid time %q changed schedule", value)
		}
	}
}

func TestDefaultCheckinAtBeijingOneAM(t *testing.T) {
	clock, _ := time.Parse("15:04", defaultCheckinTime)
	target := time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)
	if got := checkinDelay(target.Add(-time.Second), clock, "2026-12-20"); got != time.Second {
		t.Fatalf("before default check-in time: got %s", got)
	}
	if got := checkinDelay(target, clock, "2026-12-20"); got != 0 {
		t.Fatalf("at default check-in time: got %s", got)
	}
}

func TestCheckinDelay(t *testing.T) {
	clock, _ := time.Parse("15:04", "08:35")
	now := time.Date(2026, 12, 20, 0, 34, 0, 0, time.UTC)
	for _, tc := range []struct {
		offset time.Duration
		date   string
		want   time.Duration
	}{
		{0, "", time.Minute},
		{time.Minute, "", 0},
		{time.Hour, "", 0},
		{time.Hour, "2026-12-20", 23*time.Hour + time.Minute},
		{16 * time.Hour, "2026-12-20", 8*time.Hour + time.Minute},
	} {
		if got := checkinDelay(now.Add(tc.offset), clock, tc.date); got != tc.want {
			t.Errorf("%+v: got %s", tc, got)
		}
	}
}

func TestCheckinRetryBudget(t *testing.T) {
	defer func() {
		checkinStateMu.Lock()
		finishedDate, attemptDate, attempts, completed, checkinResults = "", "", 0, nil, nil
		checkinStateMu.Unlock()
	}()
	// Without a host, listing accounts fails. It must still consume the budget.
	for n := 1; n <= 4; n++ {
		runCheckin(context.Background())
		if attempts != n || (finishedDate == attemptDate) != (n == 4) {
			t.Fatalf("round %d: attempts=%d finished=%q", n, attempts, finishedDate)
		}
	}
	attemptDate = "yesterday"
	finishedDate = attemptDate
	runCheckin(context.Background())
	if attempts != 1 || finishedDate == attemptDate {
		t.Fatal("next day did not reset retries")
	}
	recordCheckin(attemptDate, "already=1", true)
	if finishedDate != attemptDate {
		t.Fatal("successful retry did not stop the schedule")
	}
}

func TestCheckinQuotaMetric(t *testing.T) {
	defer func() {
		checkinStateMu.Lock()
		checkinEnabled, schedulerTime, finishedDate, attemptDate, attempts, completed, checkinResults = false, defaultCheckinTime, "", "", 0, nil, nil
		checkinStateMu.Unlock()
	}()
	beforeClock := time.Date(2026, 12, 21, 9, 30, 0, 0, beijing)
	afterClock := time.Date(2026, 12, 21, 10, 30, 0, 0, beijing)
	today := beforeClock.Format(time.DateOnly)

	if m := checkinQuotaMetric("idx-1", beforeClock); m != nil {
		t.Fatalf("expected nil when disabled: %+v", m)
	}

	checkinStateMu.Lock()
	checkinEnabled = true
	schedulerTime = "10:00"
	checkinStateMu.Unlock()

	assertMetric := func(index string, now time.Time, key, label string, value float64) {
		t.Helper()
		m := checkinQuotaMetric(index, now)
		if m == nil || m.Key != key || m.Label != label || m.Value != value {
			t.Fatalf("expected %s %s %v, got %+v", key, label, value, m)
		}
	}
	assertMetric("idx-1", beforeClock, "checkin_attempts", "待签到（计划 10:00）", 0)
	assertMetric("idx-1", afterClock, "checkin_attempts", "等待补签", 0)

	setAccountCheckinResult(today, "idx-1", "claimed", 25)
	assertMetric("idx-1", afterClock, "checkin_count", "今日已签到", 1)
	showCredits.Store(true)
	t.Cleanup(func() { showCredits.Store(false) })
	assertMetric("idx-1", afterClock, "checkin_points", "今日签到积分", 25)

	setAccountCheckinResult(today, "idx-2", "already", 0)
	assertMetric("idx-2", afterClock, "checkin_count", "今日已签到", 1)

	setAccountCheckinResult(today, "idx-3", "failed", 0)
	recordCheckin(today, "failed=1", false)
	assertMetric("idx-3", afterClock, "checkin_attempts", "签到失败（将重试）", 1)
	for i := 1; i < maxCheckinAttempts; i++ {
		recordCheckin(today, "failed=1", false)
	}
	assertMetric("idx-3", afterClock, "checkin_attempts", "签到失败（重试已用尽）", maxCheckinAttempts)

	nextDay := time.Date(2026, 12, 22, 8, 0, 0, 0, beijing)
	assertMetric("idx-1", nextDay, "checkin_attempts", "待签到（计划 10:00）", 0)
}

func TestCheckinIdentityAndSignature(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	for _, tc := range []struct {
		region, host, profile string
		wantClaim             bool
	}{
		{"cn", "code.minimax.cn", `{"data":{"userInfo":{"uid":"other","realUserID":" AbCd9 "}}}`, true},
		{"global", "code.minimax.io", `{"user_info":{"real_user_id":"AbCd9"}}`, true},
		{"cn", "code.minimax.cn", `{"data":{"userInfo":{"uid":"other","realUserID":" "}}}`, false},
	} {
		t.Run(tc.region, func(t *testing.T) {
			var paths []string
			httpClient = &http.Client{Transport: quotaTransport(func(req *http.Request) (*http.Response, error) {
				paths = append(paths, req.URL.Path)
				q := req.URL.Query()
				body := tc.profile
				if req.URL.Host != tc.host {
					t.Fatal("wrong region")
				}
				switch req.URL.Path {
				case "/v1/api/user/info":
					if req.Method != http.MethodGet || q.Get("user_id") != "0" {
						t.Fatal("unexpected identity lookup")
					}
				case "/minimax-cloud/api/v1/signin/claim":
					raw, _ := io.ReadAll(req.Body)
					if req.Method != http.MethodPost || string(raw) != "{}" || q.Get("user_id") != "AbCd9" {
						t.Fatal("incorrect claim or identity")
					}
					path := "/minimax-cloud/api/v1/signin/claim?" + req.URL.RawQuery
					want := md5Hex(url.QueryEscape(path) + "_{}" + md5Hex(q.Get("unix")) + signSuffix)
					if req.Header.Get("yy") != want {
						t.Fatal("claim signature must cover the full path and query")
					}
					body = `{"data":{"claim_result":2}}`
				default:
					t.Fatalf("unexpected path %s", req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			_, err := claimCheckin(t.Context(), storage{Region: tc.region, AccessToken: "fake", UID: "oauth-uid"})
			want := "/v1/api/user/info"
			if tc.wantClaim {
				want += ",/minimax-cloud/api/v1/signin/claim"
			}
			if (err == nil) != tc.wantClaim || strings.Join(paths, ",") != want {
				t.Fatalf("paths %v, error %v", paths, err)
			}
		})
	}
}
