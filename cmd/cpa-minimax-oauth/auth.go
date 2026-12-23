package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const refreshSkew = 5 * time.Minute

// 旧版标签包含账号 ID 和套餐，加载时仅提取昵称。
var legacyLabel = regexp.MustCompile(`^(.+) \([0-9]+\)(?: · .+)?$`)

var planSeparator = regexp.MustCompile(`[^a-z0-9]+`)

func loginIdentity(region string, m membership) (fileName, label string) {
	id := m.AccountID
	if id == "" {
		id = rand.Text()
	}
	// 指纹用于区分账号，套餐后缀只反映登录时的档位。
	sum := sha256.Sum256([]byte(region + "\x00" + id))
	base := "minimax-" + hex.EncodeToString(sum[:8])
	if plan := strings.Trim(planSeparator.ReplaceAllString(strings.ToLower(m.planName()), "-"), "-"); plan != "" {
		base += "-" + plan
	}
	return base + ".json", strings.Join(strings.Fields(m.AccountName), " ")
}

// decodeStorage 解析凭证。宿主在 auth.parse / auth.refresh / executor 里
// 传进来的 StorageJSON 都是同一份结构。
func decodeStorage(raw []byte) (storage, error) {
	var st storage
	if len(raw) == 0 {
		return st, fmt.Errorf("credential is empty")
	}
	if errUnmarshal := json.Unmarshal(raw, &st); errUnmarshal != nil {
		return st, fmt.Errorf("decode credential: %w", errUnmarshal)
	}
	if st.AccessToken == "" {
		return st, fmt.Errorf("credential has no access_token")
	}
	if st.Region == "" {
		st.Region = "cn"
	}
	if st.Type != providerKey {
		return st, fmt.Errorf("expected minimax credential")
	}
	return st, nil
}

func encodeStorage(st storage) []byte {
	st.Type = providerKey
	raw, _ := json.MarshalIndent(st, "", "  ")
	return raw
}

// refreshIntervalSeconds 给宿主的「至少每这么久检查一次续期」回退值。
//
// 宿主只给内置 provider 配了续期提前量；插件 provider 不在 ProviderRefreshLead 表里，
// Metadata/Attributes 里又没有 refresh_interval_seconds 的话，
// nextRefreshCheckAt 走到 lead==nil 分支直接返回 shouldSchedule=false，
// auth.refresh 永远不会被调度（sdk/cliproxy/auth/auto_refresh_loop.go:409-415）。
// 取剩余寿命的一半：token 1 小时 ⇒ 约 30 分钟检查一次，最迟在到期前 5 分钟
// （NextRefreshAfter）续期。
func refreshIntervalSeconds(st storage) int {
	if st.ExpiresAt <= 0 {
		return 900
	}
	remaining := int(time.Unix(st.ExpiresAt, 0).Sub(time.Now()).Seconds())
	if remaining <= 0 {
		return 300
	}
	interval := remaining / 2
	if interval < 300 {
		interval = 300
	}
	if interval > 1800 {
		interval = 1800
	}
	return interval
}

func buildAuthData(st storage) authData {
	portal := portalCN
	if strings.EqualFold(st.Region, "global") {
		portal = portalGlobal
	}
	name := legacyLabel.ReplaceAllString(st.Label, "$1")
	label := firstNonEmpty(name, "MiniMax")
	interval := strconv.Itoa(refreshIntervalSeconds(st))
	auth := authData{
		Provider:    providerKey,
		Label:       label,
		StorageJSON: encodeStorage(st),
		// 宿主判断「有没有续期凭据」「什么时候过期」「多久检查一次」看的都是
		// Auth.Metadata，不是 StorageJSON（authAccessToken / authHasRefreshCredential /
		// ExpirationTime / authPreferredInterval）。只把 token 放 StorageJSON 里，
		// 宿主既不会主动续期，也不会在 401 时走 refresh-before-fallback。
		Metadata: map[string]any{
			"type":                     providerKey,
			"region":                   st.Region,
			"access_token":             st.AccessToken,
			"refresh_token":            st.RefreshToken,
			"expires_at":               st.ExpiresAt,
			"refresh_interval_seconds": interval,
		},
		Attributes: map[string]string{
			"oauth_provider":           portal,
			"region":                   st.Region,
			"refresh_interval_seconds": interval,
		},
		NextRefreshAfter: nextRefreshAt(st),
	}
	if st.DisableCooling != nil {
		auth.Metadata["disable_cooling"] = *st.DisableCooling
	}
	// 保留 OAuth 凭证的原始 UID，签到和额度查询另取 realUserID。
	if st.UID != "" {
		auth.Metadata["uid"] = st.UID
	}
	// OMC 只从 CPA 的 email、project_id 和文件名选择账号标题。
	// 仅提供运行时展示别名，不把用户名写入凭证的 email 字段。
	if name != "" && name != "MiniMax" {
		auth.Attributes["account_email"] = name
	}
	return auth
}

func nextRefreshAt(st storage) time.Time {
	if st.ExpiresAt <= 0 {
		return time.Now().Add(30 * time.Minute).UTC()
	}
	exp := time.Unix(st.ExpiresAt, 0)
	next := exp.Add(-refreshSkew)
	if next.Before(time.Now()) {
		// 已经过期或即将过期：立刻让宿主再刷一次。
		return time.Now().UTC()
	}
	return next.UTC()
}

// ---------------------------------------------------------------- auth.parse

func handleAuthParse(request []byte) (any, error) {
	var req authParseRequest
	if errUnmarshal := json.Unmarshal(request, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	st, errDecode := decodeStorage(req.RawJSON)
	if errDecode != nil {
		return authParseResponse{Handled: false}, nil
	}
	auth := buildAuthData(st)
	auth.ID, auth.FileName = req.FileName, req.FileName
	return authParseResponse{Handled: true, Auth: auth}, nil
}

// ---------------------------------------------------------------- auth.login.start

// pendingLogin 是设备码会话的服务端状态。
//
// 宿主要求 auth.login.start 返回的 State 长度 ≤128 且只含 [A-Za-z0-9._-]
// （internal/api/handlers/management/oauth_sessions.go:ValidateOAuthState），
// 而 device_code + PKCE verifier 一起 JSON+base64 就有 150+ 字符，会被宿主判成
// "invalid oauth state: too long" 并直接 502。所以真实状态留在插件内存里，
// State 只放一个 32 位十六进制的短 token。
const (
	defaultLoginPollInterval = 5 * time.Second
	maxLoginPollInterval     = 60 * time.Second
	retryLoginPollBackoff    = 10 * time.Second
)

type pendingLogin struct {
	mu         sync.Mutex
	Region     string
	DeviceCode string
	Verifier   string
	ExpiresAt  time.Time
	Interval   time.Duration
	NextPoll   time.Time
	Complete   *authLoginPollResponse
}

var (
	completedLoginTTL = 30 * time.Second
	loginMu           sync.Mutex
	pendingLogins     = map[string]*pendingLogin{}
)

func newLoginToken() (string, error) {
	buf := make([]byte, 16)
	if _, errRead := rand.Read(buf); errRead != nil {
		return "", errRead
	}
	return hex.EncodeToString(buf), nil
}

func savePendingLogin(token string, session *pendingLogin) {
	loginMu.Lock()
	defer loginMu.Unlock()
	// 顺带清理过期会话，避免面板上反复发起登录把 map 撑大。
	now := time.Now()
	for key, existing := range pendingLogins {
		if !existing.ExpiresAt.After(now) {
			delete(pendingLogins, key)
		}
	}
	pendingLogins[token] = session
}

func lookupPendingLogin(token string) *pendingLogin {
	loginMu.Lock()
	defer loginMu.Unlock()
	session := pendingLogins[token]
	if session == nil {
		return nil
	}
	if !session.ExpiresAt.After(time.Now()) {
		delete(pendingLogins, token)
		return nil
	}
	return session
}

func dropPendingLogin(token string) {
	loginMu.Lock()
	defer loginMu.Unlock()
	delete(pendingLogins, token)
}

func handleAuthLoginStart(ctx context.Context, request []byte) (any, error) {
	var req authLoginStartRequest
	if errUnmarshal := json.Unmarshal(request, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	region := "cn"
	if req.Provider == portalGlobal {
		region = "global"
	}
	code, verifier, errStart := startDeviceCode(ctx, region)
	if errStart != nil {
		return nil, errStart
	}
	token, errToken := newLoginToken()
	if errToken != nil {
		return nil, errToken
	}

	expiresIn := code.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 600
	}
	interval := defaultLoginPollInterval
	if code.Interval > 0 {
		interval = min(time.Duration(code.Interval)*time.Second, maxLoginPollInterval)
	}
	expiresAt := time.Now().Add(time.Duration(expiresIn) * time.Second).UTC()
	savePendingLogin(token, &pendingLogin{
		Region:     region,
		DeviceCode: code.DeviceCode,
		Verifier:   verifier,
		ExpiresAt:  expiresAt,
		Interval:   interval,
	})

	url := firstNonEmpty(code.VerificationURIComplete, code.VerificationURI)
	return authLoginStartResponse{
		Provider:  firstNonEmpty(req.Provider, portalCN),
		URL:       url,
		State:     token,
		ExpiresAt: expiresAt,
		Metadata: map[string]any{
			"user_code": code.UserCode,
			"region":    region,
			"interval":  code.Interval,
		},
	}, nil
}

// ---------------------------------------------------------------- auth.login.poll

func handleAuthLoginPoll(ctx context.Context, request []byte) (any, error) {
	var req authLoginPollRequest
	if errUnmarshal := json.Unmarshal(request, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	token := strings.TrimSpace(req.State)
	session := lookupPendingLogin(token)
	if session == nil {
		return authLoginPollResponse{Status: "error", Message: "登录会话已过期或不存在（宿主重启也会丢弃），请重新发起登录"}, nil
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	now := time.Now()
	if !session.ExpiresAt.After(now) {
		dropPendingLogin(token)
		return authLoginPollResponse{Status: "error", Message: "登录会话已过期或不存在（宿主重启也会丢弃），请重新发起登录"}, nil
	}
	if session.Complete != nil {
		return *session.Complete, nil
	}
	if now.Before(session.NextPoll) {
		return authLoginPollResponse{Status: "pending", Message: "等待浏览器里确认授权"}, nil
	}
	interval := session.Interval
	if interval <= 0 {
		interval = defaultLoginPollInterval
	}

	tok, errPoll := pollDeviceToken(ctx, session.Region, session.DeviceCode, session.Verifier)
	if errPoll != nil {
		now = time.Now()
		switch errPoll {
		case errPollSlowDown:
			// RFC 8628 §3.5 要求收到 slow_down 后在原间隔基础上增加 5 秒。
			session.Interval = min(interval+5*time.Second, maxLoginPollInterval)
			session.NextPoll = now.Add(session.Interval)
			return authLoginPollResponse{Status: "pending", Message: "等待浏览器里确认授权"}, nil
		case errPollRetry:
			session.NextPoll = now.Add(max(interval, retryLoginPollBackoff))
			return authLoginPollResponse{Status: "pending", Message: "授权服务暂时不可用，稍后重试"}, nil
		case errPollPending:
			session.NextPoll = now.Add(interval)
			return authLoginPollResponse{Status: "pending", Message: "等待浏览器里确认授权"}, nil
		}
		// 设备码作废或被拒绝，会话没必要再留。
		dropPendingLogin(token)
		return authLoginPollResponse{Status: "error", Message: errPoll.Error()}, nil
	}

	expiresAt := time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	if tok.ExpiresIn <= 0 {
		expiresAt = time.Now().Add(time.Hour)
	}
	st := storage{
		Type:         providerKey,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    expiresAt.Unix(),
		Region:       session.Region,
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	m, _ := fetchMembership(lookup, st)
	fileName, label := loginIdentity(st.Region, m)
	st.Label = label
	auth := buildAuthData(st)
	auth.ID, auth.FileName = fileName, fileName
	out := authLoginPollResponse{Status: "success", Auth: auth}
	session.Complete = &out
	session.DeviceCode, session.Verifier = "", ""
	// 只为宿主短时间内重复查询保留凭证，停机时也要释放。
	loginMu.Lock()
	if until := time.Now().Add(completedLoginTTL); until.Before(session.ExpiresAt) {
		session.ExpiresAt = until
	}
	loginMu.Unlock()
	if !lifecycle.spawn(func(work context.Context) {
		timer := time.NewTimer(time.Until(session.ExpiresAt))
		defer timer.Stop()
		select {
		case <-work.Done():
		case <-timer.C:
		}
		loginMu.Lock()
		if pendingLogins[token] == session {
			delete(pendingLogins, token)
		}
		loginMu.Unlock()
	}) {
		dropPendingLogin(token)
	}
	return out, nil
}

// ---------------------------------------------------------------- auth.refresh

func handleAuthRefresh(ctx context.Context, request []byte) (any, error) {
	var req authRefreshRequest
	if errUnmarshal := json.Unmarshal(request, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	st, errDecode := decodeStorage(req.StorageJSON)
	if errDecode != nil {
		return nil, errDecode
	}
	if st.RefreshToken == "" {
		return nil, fmt.Errorf("credential has no refresh_token; please sign in again")
	}
	tok, errRefresh := refreshAccessToken(ctx, st.Region, st.RefreshToken)
	if errRefresh != nil {
		// 宿主对刷新失败的日志只在 debug 级别，出问题时什么都看不到；而刷新失败的
		// 分类结果决定凭据是「5 分钟后自己再来」还是「被永久摘出轮询池」，
		// 必须留痕，否则下次掉线又是从零开始猜。
		hostLog("", "error", "cpa-minimax-oauth: auth.refresh failed", map[string]any{
			"error": errRefresh.Error(),
		})
		return nil, errRefresh
	}
	expiresAt := time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	if tok.ExpiresIn <= 0 {
		expiresAt = time.Now().Add(time.Hour)
	}
	st.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		// refresh_token 每次轮换，必须用新的。
		st.RefreshToken = tok.RefreshToken
	}
	st.ExpiresAt = expiresAt.Unix()
	// 刷新时 CPA 会沿用原文件名，避免账号改名或换套餐导致凭证搬家。
	auth := buildAuthData(st)
	auth.ID = req.AuthID
	return authRefreshResponse{Auth: auth, NextRefreshAfter: auth.NextRefreshAfter}, nil
}
