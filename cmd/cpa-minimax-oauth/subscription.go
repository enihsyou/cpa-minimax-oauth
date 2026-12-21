package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Never include upstream bodies or identity-bearing URLs in quota diagnostics.
func readQuotaJSON(req *http.Request, st storage, out any) error {
	req.Header.Set("Authorization", "Bearer "+st.AccessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MiniMaxCode")
	resp, err := httpClient.Do(req)
	if err != nil {
		return errors.New("quota request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("quota HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var envelope struct {
		Status struct{ Code int } `json:"statusInfo"`
		Base   struct {
			Code int `json:"status_code"`
		} `json:"base_resp"`
		Data json.RawMessage `json:"data"`
	}
	if err != nil || json.Unmarshal(raw, &envelope) != nil || envelope.Status.Code != 0 || envelope.Base.Code != 0 {
		return errors.New("quota response unavailable")
	}
	// Some Matrix responses carry membership fields alongside data.
	if json.Unmarshal(raw, out) != nil || (len(envelope.Data) > 0 && json.Unmarshal(envelope.Data, out) != nil) {
		return errors.New("invalid quota response")
	}
	return nil
}

func matrixQuota(ctx context.Context, st storage, path, body string, out any) error {
	now := time.Now()
	_, offset := now.Zone()
	ms, sec := strconv.FormatInt(now.UnixMilli(), 10), strconv.FormatInt(now.Unix(), 10)
	lang, region := langFor(st.Region), "cn"
	if lang == "en" {
		region = "en"
	}
	query := url.Values{
		"device_platform": {"web"}, "biz_id": {"3"}, "app_id": {"3001"}, "version_code": {"22201"},
		"unix": {ms}, "timezone_offset": {strconv.Itoa(offset)}, "sys_language": {lang}, "lang": {lang},
		"device_id": {"0"}, "user_id": {firstNonEmpty(st.UID, "0")}, "client": {"desktop"}, "region": {region}, "is_desktop": {"1"},
	}
	path += "?" + query.Encode()
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	origin := strings.TrimSuffix(siteFor(st.Region).cloud, "/minimax-cloud/api/v1")
	req, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-timestamp", sec)
	req.Header.Set("x-signature", md5Hex(sec+signSalt+body))
	req.Header.Set("yy", md5Hex(url.QueryEscape(path)+"_"+firstNonEmpty(body, "{}")+md5Hex(ms)+signSuffix))
	return readQuotaJSON(req, st, out)
}

type membership struct {
	Expires int64       `json:"token_plan_expires_at"`
	Tokens  json.Number `json:"tp_remains"`
	Credits struct {
		Total json.Number `json:"total_remaining_amount"`
		Free  json.Number `json:"free_remaining_amount"`
		Paid  json.Number `json:"purchased_remaining_amount"`
	} `json:"op_credit_summary"`
	AccountID   string `json:"-"`
	AccountName string `json:"-"`
	Subscribed  bool   `json:"has_token_plan"`
	Group       string `json:"op_group_id"`
	Type        string `json:"subscription_type"`
	Tier        string `json:"token_plan_tier"`
	Combo       string `json:"token_plan_combo_id"`
}

func fetchMembership(ctx context.Context, st storage) (membership, error) {
	// OAuth storage UID is not the Matrix realUserID.
	st.UID = ""
	type profile struct {
		ID             string `json:"realUserID"`
		LegacyID       string `json:"real_user_id"`
		Nickname       string `json:"subUserName"`
		LegacyNickname string `json:"sub_user_name"`
		Name           string `json:"name"`
		UserName       string `json:"userName"`
		LegacyName     string `json:"user_name"`
	}
	var user struct {
		Info   profile `json:"userInfo"`
		Legacy profile `json:"user_info"`
	}
	if err := matrixQuota(ctx, st, "/v1/api/user/info", "", &user); err != nil {
		return membership{}, err
	}
	info := user.Info
	if info.ID == "" && info.LegacyID == "" {
		info = user.Legacy
	}
	st.UID = strings.TrimSpace(firstNonEmpty(info.ID, info.LegacyID))
	if st.UID == "" {
		return membership{}, errors.New("missing quota identity")
	}
	// 登录命名只需要账号，后续套餐查询失败也保留已获取的身份。
	m := membership{
		AccountID:   st.UID,
		AccountName: firstNonEmpty(info.Nickname, info.LegacyNickname, info.Name, info.UserName, info.LegacyName),
	}
	var extra struct {
		Workspaces []struct {
			Kind *int            `json:"workspace_type"`
			ID   json.RawMessage `json:"workspace_id"`
			membership
		} `json:"workspaces"`
	}
	if err := matrixQuota(ctx, st, "/matrix/api/v1/user/get_user_extra_info", "{}", &extra); err != nil {
		return m, err
	}
	for _, w := range extra.Workspaces {
		if w.Kind == nil || *w.Kind != 0 || len(w.ID) == 0 {
			continue
		}
		body, _ := json.Marshal(map[string]json.RawMessage{"workspace_id": w.ID})
		w.AccountID, w.AccountName = m.AccountID, m.AccountName
		m = w.membership
		err := matrixQuota(ctx, st, "/matrix/api/v1/commerce/get_membership_info", string(body), &m)
		if err != nil && !w.Subscribed {
			return m, err
		}
		m.Subscribed = m.Subscribed || w.Subscribed
		m.Group = firstNonEmpty(w.Group, m.Group)
		m.Type = firstNonEmpty(m.Type, w.Type)
		m.Tier = firstNonEmpty(m.Tier, w.Tier)
		m.Combo = firstNonEmpty(m.Combo, w.Combo)
		return m, nil
	}
	return m, errors.New("missing personal workspace")
}

func (m membership) planName() string {
	if !m.Subscribed {
		return ""
	}
	name := map[string]string{"mplan": "M Plan", "token_plan": "Token Plan", "agent_plan": "Agent Plan"}[m.Type]
	return strings.TrimSpace(firstNonEmpty(name, "MiniMax") + " " + m.Tier)
}

func openPlatformOrigin(region string) string {
	if strings.EqualFold(region, "global") {
		return "https://platform.minimax.io"
	}
	return "https://www.minimaxi.com"
}

type resetCard struct {
	CardID     string `json:"card_id"`
	SourceType string `json:"source_type"`
	OutBizNo   string `json:"out_biz_no"`
	ExpireTime int64  `json:"expire_time"`
	CreateTime int64  `json:"create_time"`
}

const (
	resetCardPageSize = 20
	resetCardMaxPages = 5
)

func fetchResetCards(ctx context.Context, st storage, group string, now time.Time) ([]resetCard, error) {
	origin := openPlatformOrigin(st.Region)
	nowMS := now.UnixMilli()
	var usable []resetCard
	seen := 0
	for page := 1; page <= resetCardMaxPages; page++ {
		target := fmt.Sprintf("%s/backend/account/reset_card/list?page=%d&size=%d", origin, page, resetCardPageSize)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		if group != "" {
			req.Header.Set("X-Group-Id", group)
		}
		var out struct {
			Cards []resetCard `json:"cards"`
			Total int         `json:"total"`
		}
		if err := readQuotaJSON(req, st, &out); err != nil {
			return nil, err
		}
		seen += len(out.Cards)
		for _, c := range out.Cards {
			if c.SourceType != "" && c.OutBizNo != "" && c.ExpireTime > nowMS {
				usable = append(usable, c)
			}
		}
		if len(out.Cards) < resetCardPageSize || (out.Total > 0 && seen >= out.Total) {
			break
		}
	}
	slices.SortFunc(usable, func(a, b resetCard) int {
		if c := cmp.Compare(a.ExpireTime, b.ExpireTime); c != 0 {
			return c
		}
		if c := cmp.Compare(a.CreateTime, b.CreateTime); c != 0 {
			return c
		}
		return cmp.Compare(a.CardID, b.CardID)
	})
	return usable, nil
}

// 单次调用核销指定重置卡（不做额外重试）；(source_type, out_biz_no) 为上游幂等键。
func useResetCard(ctx context.Context, st storage, group string, card resetCard) (string, error) {
	if card.SourceType == "" || card.OutBizNo == "" {
		return "", errors.New("missing reset card identity")
	}
	body, err := json.Marshal(map[string]string{
		"source_type": card.SourceType,
		"out_biz_no":  card.OutBizNo,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openPlatformOrigin(st.Region)+"/backend/account/reset_card/use", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if group != "" {
		req.Header.Set("X-Group-Id", group)
	}
	var out struct {
		Outcome string `json:"outcome"`
	}
	if err := readQuotaJSON(req, st, &out); err != nil {
		return "", err
	}
	return strings.ToUpper(strings.TrimSpace(out.Outcome)), nil
}

func fetchPlan(ctx context.Context, st storage) (quotaFetchResponse, error) {
	var out quotaFetchResponse
	m, err := fetchMembership(ctx, st)
	if err != nil {
		return out, err
	}
	for _, metric := range []struct {
		key, label, unit string
		amount           json.Number
	}{
		{"credits", "积分余额", "credits", m.Credits.Total},
		{"credits_free", "免费积分", "credits", m.Credits.Free},
		{"credits_paid", "付费积分", "credits", m.Credits.Paid},
		{"tp_remains", "tp_remains", "", m.Tokens},
	} {
		if value, err := metric.amount.Float64(); err == nil && value >= 0 && (metric.key != "tp_remains" || m.Subscribed) {
			out.Summary = append(out.Summary, quotaMetric{Key: metric.key, Label: metric.label, Unit: metric.unit, Value: value, Format: "number"})
		}
	}
	if !m.Subscribed {
		out.weeklyChecked = true
		return out, nil
	}
	out.Subscription = &quotaSubscription{Plan: m.planName(), TierName: m.Tier, TierID: m.Combo}
	if m.Group == "" {
		return out, errors.New("missing subscription group")
	}
	var cards []resetCard
	cardsDone := make(chan struct{})
	go func() {
		defer close(cardsDone)
		cards, _ = fetchResetCards(ctx, st, m.Group, time.Now())
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openPlatformOrigin(st.Region)+"/v1/api/openplatform/coding_plan/remains?business=Agent&device_platform=desktop", nil)
	if err != nil {
		<-cardsDone
		out.resetCards = cards
		return out, err
	}
	req.Header.Set("X-Group-Id", m.Group)
	var remains struct {
		Models []map[string]any `json:"model_remains"`
	}
	errRemains := readQuotaJSON(req, st, &remains)
	<-cardsDone
	out.resetCards = cards
	if errRemains != nil {
		return out, errRemains
	}
	for _, model := range remains.Models {
		id, _ := model["model_name"].(string)
		if !strings.EqualFold(id, "general") {
			continue
		}
		now := time.Now()
		// 百分比可能经舍入变成零，只接受上游明确的用尽状态。
		switch model["current_weekly_status"] {
		case float64(1), float64(3):
			out.weeklyChecked = true
		case float64(2):
			if end, ok := model["weekly_end_time"].(float64); ok && end > 0 {
				out.weeklyReset = time.UnixMilli(int64(end))
			} else if ms, ok := model["weekly_remains_time"].(float64); ok && ms > 0 {
				out.weeklyReset = now.Add(time.Duration(ms) * time.Millisecond)
			}
		}
		buckets := planBuckets(model, now)
		if len(buckets) > 0 {
			if m.Expires > 0 {
				expiry := time.UnixMilli(m.Expires)
				if m.Expires < 1e12 {
					expiry = time.Unix(m.Expires, 0)
				}
				buckets[len(buckets)-1].Description += "，套餐到期 " + expiry.In(beijing).Format(time.DateOnly)
			}
			out.Groups = []quotaGroup{{DisplayName: out.Subscription.Plan, Buckets: buckets}}
			return out, nil
		}
	}
	return out, errors.New("missing shared quota")
}

func planBuckets(model map[string]any, now time.Time) []quotaBucket {
	var buckets []quotaBucket
	for _, w := range []struct{ prefix, label, reset string }{
		{"current_interval_", "5h", "remains_time"},
		{"current_weekly_", "weekly", "weekly_remains_time"},
	} {
		b := quotaBucket{Window: w.label}
		if model[w.prefix+"status"] == float64(3) {
			b.RemainingFraction = 1
			b.Description = "不限量"
		} else {
			raw, exists := model[w.prefix+"remaining_percent"]
			pct, ok := raw.(float64)
			if !exists {
				// Legacy usage_count is the remaining count, despite its name.
				total, _ := model[w.prefix+"total_count"].(float64)
				left, found := model[w.prefix+"usage_count"].(float64)
				if !found || total <= 0 {
					continue
				}
				pct, ok = left/total*100, true
			}
			if !ok || pct < 0 || pct > 100 {
				continue
			}
			b.RemainingFraction = pct / 100
			b.Description = fmt.Sprintf("剩余 %g%%", pct)
		}
		if ms, ok := model[w.reset].(float64); ok && ms >= 0 {
			b.ResetTime = now.Add(time.Duration(ms) * time.Millisecond).UTC().Format(time.RFC3339)
		}
		buckets = append(buckets, b)
	}
	return buckets
}
