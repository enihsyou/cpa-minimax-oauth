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
	defaultCheckinTime = "10:00"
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

type checkinResult struct {
	authIndex string
	Account   string      `json:"account,omitempty"`
	Status    string      `json:"status"`
	Day       int         `json:"day,omitempty"`
	Points    int         `json:"points,omitempty"`
	Expire    string      `json:"expire_at,omitempty"`
	Detail    string      `json:"detail,omitempty"`
	Panel     []signinDay `json:"panel,omitempty"`
}

// signinDay 是 claim 响应里 data.panel.days 的一项——claim 本身就带连签面板，
// 不需要另开 /signin/status（那个接口还要求 timezone_id）。
// status 目前只观测到 3（对应已领完的日子），其余取值不猜语义，面板上不标注。
type signinDay struct {
	Day    int  `json:"day"`
	Points int  `json:"points"`
	Status int  `json:"status"`
	Today  bool `json:"today"`
	Bonus  int  `json:"bonus_points,omitempty"`
}

func parseSigninPanel(raw any) []signinDay {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	days := make([]signinDay, 0, len(list))
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		day := signinDay{}
		if v, ok := entry["day_no"].(float64); ok {
			day.Day = int(v)
		}
		if v, ok := entry["points"].(float64); ok {
			day.Points = int(v)
		}
		if v, ok := entry["status"].(float64); ok {
			day.Status = int(v)
		}
		if v, ok := entry["bonus_points"].(float64); ok {
			day.Bonus = int(v)
		}
		if v, ok := entry["is_today"].(bool); ok {
			day.Today = v
		}
		days = append(days, day)
	}
	return days
}

var (
	beijing         = time.FixedZone("UTC+8", 8*3600)
	schedulerTime   = defaultCheckinTime
	checkinMu       sync.Mutex
	lastCheckinDate string // 北京时间的日期，避免同一自然日重复打点
	lastCheckinAt   time.Time
	lastResults     []checkinResult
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

// runCheckin 对全部账号执行一次签到。claim 是幂等的：
// claim_result=1 本次领取成功，=2 今天已经领过。
func runCheckin(ctx context.Context, automatic bool) ([]checkinResult, error) {
	now := time.Now().In(beijing)
	completed := make(map[string]checkinResult)
	if automatic {
		checkinMu.Lock()
		if lastCheckinAt.In(beijing).Format(time.DateOnly) == now.Format(time.DateOnly) {
			for _, r := range lastResults {
				if r.Status != "error" && r.authIndex != "" {
					completed[r.authIndex] = r
				}
			}
		}
		checkinMu.Unlock()
	}
	accounts, errList := listPluginAccounts()
	if errList != nil {
		return nil, fmt.Errorf("list accounts: %w", errList)
	}
	results := make([]checkinResult, 0, len(accounts))
	for _, entry := range accounts {
		if previous, ok := completed[entry.AuthIndex]; ok {
			results = append(results, previous)
			continue
		}
		label := firstNonEmpty(entry.Label, entry.Name, entry.ID, entry.AuthIndex)
		st, errLoad := loadAccountStorage(entry.AuthIndex)
		if errLoad != nil {
			results = append(results, checkinResult{Account: label, Status: "error", Detail: errLoad.Error()})
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		out, errClaim := claimCheckin(callCtx, st)
		cancel()
		if errClaim != nil {
			results = append(results, checkinResult{Account: label, Status: "error", Detail: errClaim.Error()})
			continue
		}
		base, _ := out["base_resp"].(map[string]any)
		if code, ok := base["status_code"].(float64); ok && code != 0 {
			msg, _ := base["status_msg"].(string)
			results = append(results, checkinResult{authIndex: entry.AuthIndex, Account: label, Status: "not-claimable", Detail: fmt.Sprintf("%d %s", int(code), msg)})
			continue
		}
		data, _ := out["data"].(map[string]any)
		result := checkinResult{authIndex: entry.AuthIndex, Account: label, Status: "claimed"}
		if v, ok := data["claim_result"].(float64); ok && int(v) == 2 {
			result.Status = "already"
		}
		if v, ok := data["day_no"].(float64); ok {
			result.Day = int(v)
		}
		if v, ok := data["points"].(float64); ok {
			result.Points = int(v)
		}
		if v, ok := data["expire_at_ms"].(float64); ok && v > 0 {
			result.Expire = time.UnixMilli(int64(v)).Format("2006-01-02 15:04")
		}
		if panel, ok := data["panel"].(map[string]any); ok {
			result.Panel = parseSigninPanel(panel["days"])
		}
		results = append(results, result)
	}

	checkinMu.Lock()
	lastResults = results
	lastCheckinAt = now
	// claim 幂等。部分账号临时失败时，下轮仍要给它们重试机会。
	if checkinComplete(results) {
		lastCheckinDate = now.Format(time.DateOnly)
	}
	checkinMu.Unlock()
	return results, nil
}

func checkinComplete(results []checkinResult) bool {
	for _, r := range results {
		if r.Status == "error" {
			return false
		}
	}
	return len(results) > 0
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
	checkinMu.Lock()
	defer checkinMu.Unlock()
	return checkinDelay(time.Now(), clock, lastCheckinDate)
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
		WeeklyCooldown    bool   `yaml:"cooldown-on-weekly-limit"`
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
	showCreditDetails.Store(cfg.ShowCreditDetails)
	weeklyCooldown.Store(cfg.WeeklyCooldown)
	if !cfg.WeeklyCooldown {
		weeklyResets.Clear()
	}
	inference.setLimit(cfg.MaxConcurrency)
	setCheckinScheduler(cfg.AutoCheckin, clock)
	return nil
}

func setCheckinScheduler(enabled bool, clock time.Time) {
	schedulerMu.Lock()
	defer schedulerMu.Unlock()
	value := clock.Format("15:04")
	if schedulerTime == value && enabled == (schedulerCancel != nil) {
		return
	}
	stopCheckinLocked()
	schedulerTime = value
	if !enabled {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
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
					callCtx, finish := context.WithTimeout(ctx, 2*time.Minute)
					_, _ = runCheckin(callCtx, true)
					finish()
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
}

// checkinNotice 是当前上游行为的说明：claim 只发放积分，不会触发重置卡获取。
// 上游哪天支持一并领取，改这一处就够了。
const checkinNotice = "签到仅发放积分，不会触发重置卡获取"

func checkinState() map[string]any {
	schedulerMu.Lock()
	enabled := schedulerCancel != nil
	value := schedulerTime
	schedulerMu.Unlock()

	checkinMu.Lock()
	defer checkinMu.Unlock()
	state := map[string]any{
		"auto_checkin": enabled,
		"checkin_time": value,
		"last_date":    lastCheckinDate,
		"notice":       checkinNotice,
	}
	if !lastCheckinAt.IsZero() {
		state["last_run_at"] = lastCheckinAt.Format(time.RFC3339)
	}
	if lastResults != nil {
		// 状态摘要省略账号和错误详情。
		results := append([]checkinResult(nil), lastResults...)
		for i := range results {
			results[i].Account, results[i].Detail = "", ""
		}
		state["results"] = results
	}
	return state
}
