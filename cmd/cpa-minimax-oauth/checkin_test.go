package main

import (
	"context"
	"encoding/json"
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
	defer stopCheckinScheduler()
	clock, _ := time.Parse("15:04", defaultCheckinTime)
	for _, method := range []string{"plugin.quiesce", "plugin.shutdown"} {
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
	if err := apply(""); err != nil || schedulerTime != "10:00" {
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

func TestCheckinQuotaView(t *testing.T) {
	defer func() {
		checkinStateMu.Lock()
		checkinEnabled, schedulerTime, finishedDate, attemptDate, attempts, completed, checkinResults = false, defaultCheckinTime, "", "", 0, nil, nil
		checkinStateMu.Unlock()
	}()
	beforeClock := time.Date(2026, 12, 21, 9, 30, 0, 0, beijing)
	afterClock := time.Date(2026, 12, 21, 10, 30, 0, 0, beijing)
	today := beforeClock.Format(time.DateOnly)

	// 关闭自动签到时不展示。
	if m, g := checkinQuotaView("idx-1", beforeClock); m != nil || g != nil {
		t.Fatalf("expected nil when disabled: %+v %+v", m, g)
	}

	checkinStateMu.Lock()
	checkinEnabled = true
	schedulerTime = "10:00"
	checkinStateMu.Unlock()

	if m, g := checkinQuotaView("idx-1", beforeClock); m != nil || g == nil || g.Buckets[0].Description != "待签到（计划 10:00）" {
		t.Fatalf("before schedule: %+v %+v", m, g)
	}
	if m, g := checkinQuotaView("idx-1", afterClock); m != nil || g == nil || g.Buckets[0].Description != "状态未知（等待补签）" {
		t.Fatalf("after schedule unknown: %+v %+v", m, g)
	}

	setAccountCheckinResult(today, "idx-1", "claimed", 25)
	m, g := checkinQuotaView("idx-1", afterClock)
	if m == nil || m.Key != "checkin_points" || m.Value != 25 || g == nil || g.Buckets[0].RemainingFraction != 1 || g.Buckets[0].Description != "已签到，获得 25 积分" {
		t.Fatalf("claimed view: %+v %+v", m, g)
	}

	setAccountCheckinResult(today, "idx-2", "already", 0)
	if m, g := checkinQuotaView("idx-2", afterClock); m != nil || g == nil || g.Buckets[0].RemainingFraction != 1 || g.Buckets[0].Description != "今日已签到" {
		t.Fatalf("already view: %+v %+v", m, g)
	}

	setAccountCheckinResult(today, "idx-3", "failed", 0)
	recordCheckin(today, "failed=1", false)
	if m, g := checkinQuotaView("idx-3", afterClock); m != nil || g == nil || g.Buckets[0].RemainingFraction != 0 || g.Buckets[0].Description != "签到失败（重试 1/4）" {
		t.Fatalf("failed retry view: %+v %+v", m, g)
	}

	// 次日自动重置为待签到。
	nextDay := time.Date(2026, 12, 22, 8, 0, 0, 0, beijing)
	if m, g := checkinQuotaView("idx-1", nextDay); m != nil || g == nil || g.Buckets[0].Description != "待签到（计划 10:00）" {
		t.Fatalf("next day rollover: %+v %+v", m, g)
	}
}
