package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	maxCheckinAttempts = 4
	defaultCheckinTime = "00:00"
	methodHostAuthList = "host.auth.list"
	methodHostAuthGet  = "host.auth.get"
)

// hostAuthEntry 是 host.auth.list 返回的账号条目（只取用得到的字段）。
type hostAuthEntry struct {
	ID        string `json:"id"`
	AuthIndex string `json:"auth_index"`
	Name      string `json:"name"`
	Label     string `json:"label"`
	Provider  string `json:"provider"`
	Type      string `json:"type"`
	Disabled  bool   `json:"disabled"`
}

type hostAuthListResponse struct {
	Files []hostAuthEntry `json:"files"`
}

type hostAuthGetResponse struct {
	AuthIndex string          `json:"auth_index"`
	Name      string          `json:"name"`
	JSON      json.RawMessage `json:"json"`
}

type checkinRecord struct {
	status string // "claimed", "already", "failed"
	points int
}

var (
	beijing         = time.FixedZone("UTC+8", 8*3600)
	checkinStateMu  sync.Mutex
	checkinEnabled  bool
	schedulerTime   = defaultCheckinTime
	finishedDate    string // 全部完成或用尽当日重试次数。
	attempts        int
	attemptDate     string
	completed       map[string]bool
	checkinResults  map[string]checkinRecord
	schedulerMu     sync.Mutex
	schedulerCancel context.CancelFunc
	schedulerDone   chan struct{}
)

// listPluginAccounts 通过宿主枚举本插件的账号。
func listPluginAccounts() ([]hostAuthEntry, error) {
	raw, errCall := hostCall(methodHostAuthList, map[string]any{})
	if errCall != nil {
		return nil, errCall
	}
	var out hostAuthListResponse
	if errUnmarshal := json.Unmarshal(raw, &out); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	accounts := make([]hostAuthEntry, 0, len(out.Files))
	for _, entry := range out.Files {
		provider := firstNonEmpty(entry.Provider, entry.Type)
		if provider != providerKey || entry.Disabled {
			continue
		}
		accounts = append(accounts, entry)
	}
	return accounts, nil
}

func loadAccountStorage(authIndex string) (storage, error) {
	raw, errCall := hostCall(methodHostAuthGet, map[string]any{"auth_index": authIndex})
	if errCall != nil {
		return storage{}, errCall
	}
	var got hostAuthGetResponse
	if errUnmarshal := json.Unmarshal(raw, &got); errUnmarshal != nil {
		return storage{}, errUnmarshal
	}
	return decodeStorage(got.JSON)
}

// claim 是幂等操作，面板的状态值不能用来判断是否可领取。
func claimResult(out map[string]any) (status string, points int) {
	base, _ := out["base_resp"].(map[string]any)
	if code, exists := base["status_code"]; exists && code != float64(0) {
		return "failed", 0
	}
	data, _ := out["data"].(map[string]any)
	switch data["claim_result"] {
	case float64(1):
		value, _ := data["points"].(float64)
		return "claimed", int(value)
	case float64(2):
		return "already", 0
	default:
		return "failed", 0
	}
}

// 只有调度器写入完成记录，重配置会先等待旧调度器退出。
func runCheckin(ctx context.Context) {
	date := time.Now().In(beijing).Format(time.DateOnly)
	checkinStateMu.Lock()
	if date != attemptDate {
		attemptDate, completed, checkinResults, attempts = date, make(map[string]bool), make(map[string]checkinRecord), 0
	}
	doneSet := make(map[string]bool, len(completed))
	for k, v := range completed {
		doneSet[k] = v
	}
	checkinStateMu.Unlock()

	accounts, err := listPluginAccounts()
	if err != nil {
		recordCheckin(date, "cannot list accounts", false)
		return
	}
	if len(accounts) == 0 {
		return
	}
	counts := map[string]int{}
	for _, entry := range accounts {
		if doneSet[entry.AuthIndex] {
			continue
		}
		st, err := loadAccountStorage(entry.AuthIndex)
		if err != nil {
			counts["failed"]++
			setAccountCheckinResult(date, entry.AuthIndex, "failed", 0)
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		out, err := claimCheckin(callCtx, st)
		cancel()
		if err != nil {
			counts["failed"]++
			setAccountCheckinResult(date, entry.AuthIndex, "failed", 0)
			continue
		}
		status, points := claimResult(out)
		counts[status]++
		counts["points"] += points
		setAccountCheckinResult(date, entry.AuthIndex, status, points)
	}
	if ctx.Err() == context.Canceled {
		return
	}
	summary := fmt.Sprintf("claimed=%d already=%d failed=%d points=%d", counts["claimed"], counts["already"], counts["failed"], counts["points"])
	recordCheckin(date, summary, counts["failed"] == 0)
}

func setAccountCheckinResult(date, authIndex, status string, points int) {
	if authIndex == "" {
		return
	}
	checkinStateMu.Lock()
	defer checkinStateMu.Unlock()
	if attemptDate != date {
		attemptDate, completed, checkinResults, attempts = date, make(map[string]bool), make(map[string]checkinRecord), 0
	}
	if checkinResults == nil {
		checkinResults = make(map[string]checkinRecord)
	}
	if completed == nil {
		completed = make(map[string]bool)
	}
	checkinResults[authIndex] = checkinRecord{status: status, points: points}
	if status != "failed" {
		completed[authIndex] = true
	}
}

func recordCheckin(date, summary string, success bool) {
	checkinStateMu.Lock()
	attempts++
	curAttempts := attempts
	level, next := "warn", "retry in 20m"
	if success || attempts >= maxCheckinAttempts {
		finishedDate = date
		next = "retries exhausted"
		if success {
			level, next = "info", "done"
		}
	}
	checkinStateMu.Unlock()
	// CPA 的默认文本日志格式不显示自定义字段。
	hostLog("", level, fmt.Sprintf("minimax checkin %s attempt=%d/%d %s", summary, curAttempts, maxCheckinAttempts, next), nil)
}

// checkinQuotaMetric 返回内存中已记录的当日签到状态，不发起任何上游请求。
func checkinQuotaMetric(authIndex string, now time.Time) *quotaMetric {
	if authIndex == "" {
		return nil
	}
	today := now.In(beijing).Format(time.DateOnly)
	checkinStateMu.Lock()
	enabled := checkinEnabled
	schedule := schedulerTime
	sameDay := attemptDate == today
	finished := finishedDate == today
	curAttempts := attempts
	var rec checkinRecord
	var hasRec bool
	if sameDay && checkinResults != nil {
		rec, hasRec = checkinResults[authIndex]
	}
	checkinStateMu.Unlock()

	if !enabled {
		return nil
	}
	metric := &quotaMetric{Key: "checkin_attempts", Unit: "次", Format: "number"}
	switch {
	case hasRec && rec.status == "claimed" && showCredits.Load():
		return &quotaMetric{Key: "checkin_points", Label: "今日签到积分", Value: float64(rec.points), Unit: "credits", Format: "number"}
	case hasRec && (rec.status == "already" || rec.status == "claimed"):
		return &quotaMetric{Key: "checkin_count", Label: "今日已签到", Value: 1, Unit: "次", Format: "number"}
	case hasRec && rec.status == "failed":
		metric.Value = float64(curAttempts)
		metric.Label = "签到失败（将重试）"
		if finished {
			metric.Label = "签到失败（重试已用尽）"
		}
	default:
		clock, err := time.Parse("15:04", schedule)
		if err == nil && checkinDelay(now, clock, "") > 0 {
			metric.Label = fmt.Sprintf("待签到（计划 %s）", schedule)
		} else {
			metric.Label = "等待补签"
		}
	}
	return metric
}

// 当天错过计划时间就补签。跨过午夜后按新一天的计划执行。
func checkinDelay(now, clock time.Time, completedDate string) time.Duration {
	now = now.In(beijing)
	target := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, beijing)
	if completedDate == now.Format(time.DateOnly) {
		target = target.AddDate(0, 0, 1)
	}
	return max(0, target.Sub(now))
}

func nextCheckinDelay(clock time.Time) time.Duration {
	checkinStateMu.Lock()
	doneDate := finishedDate
	checkinStateMu.Unlock()
	return checkinDelay(time.Now(), clock, doneDate)
}

func configurePlugin(request []byte) error {
	var req struct {
		ConfigYAML []byte `json:"config_yaml"`
	}
	if len(request) > 0 {
		if err := json.Unmarshal(request, &req); err != nil {
			return err
		}
	}
	cfg := struct {
		ShowCredits       bool   `yaml:"show-credits"`
		ShowCreditBar     bool   `yaml:"show-credit-bar"`
		ShowCreditDetails bool   `yaml:"show-credit-details"`
		MaxConcurrency    int    `yaml:"max-concurrency"`
		AutoCheckin       bool   `yaml:"auto-checkin"`
		CheckinTime       string `yaml:"checkin-time"`
	}{MaxConcurrency: defaultMaxConcurrency, AutoCheckin: true, CheckinTime: defaultCheckinTime}
	if err := yaml.Unmarshal(req.ConfigYAML, &cfg); err != nil {
		return fmt.Errorf("invalid plugin configuration: %w", err)
	}
	clock, err := time.Parse("15:04", cfg.CheckinTime)
	if err != nil || len(cfg.CheckinTime) != 5 {
		return fmt.Errorf("invalid checkin-time %q: expected HH:MM (00:00–23:59)", cfg.CheckinTime)
	}
	if cfg.MaxConcurrency < 0 {
		return fmt.Errorf("max-concurrency must be non-negative")
	}
	showCredits.Store(cfg.ShowCredits)
	showCreditBar.Store(cfg.ShowCreditBar)
	showCreditDetails.Store(cfg.ShowCreditDetails)
	inference.setLimit(cfg.MaxConcurrency)
	setCheckinScheduler(cfg.AutoCheckin, clock)
	return nil
}

func setCheckinScheduler(enabled bool, clock time.Time) {
	schedulerMu.Lock()
	defer schedulerMu.Unlock()
	value := clock.Format("15:04")
	checkinStateMu.Lock()
	same := schedulerTime == value && checkinEnabled == enabled && enabled == (schedulerCancel != nil)
	checkinStateMu.Unlock()
	if same {
		return
	}
	stopCheckinLocked()
	checkinStateMu.Lock()
	schedulerTime = value
	checkinEnabled = enabled
	checkinStateMu.Unlock()
	if !enabled {
		return
	}
	parent, ok := lifecycle.activeContext()
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	schedulerCancel = cancel
	schedulerDone = make(chan struct{})
	go func() {
		defer close(schedulerDone)
		// 等 CPA 加载凭证后再补签。
		timer := time.NewTimer(20 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				delay := nextCheckinDelay(clock)
				if delay == 0 {
					runCheckinSafe(ctx)
					delay = nextCheckinDelay(clock)
					if delay == 0 {
						delay = 20 * time.Minute
					}
				}
				timer.Reset(delay)
			}
		}
	}()
}

func runCheckinSafe(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			logRecoveredPanic("", "checkin.scheduler", r)
		}
	}()
	callCtx, finish := context.WithTimeout(ctx, 2*time.Minute)
	defer finish()
	runCheckin(callCtx)
}

// 在宿主释放 C 回调之前，等定时任务退出。重新注册时可再次启动。
func stopCheckinScheduler() {
	schedulerMu.Lock()
	defer schedulerMu.Unlock()
	stopCheckinLocked()
}

func stopCheckinLocked() {
	if schedulerCancel != nil {
		schedulerCancel()
		<-schedulerDone
		schedulerCancel = nil
	}
	checkinStateMu.Lock()
	checkinEnabled = false
	checkinStateMu.Unlock()
}
