package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	clientID   = "mcode-public"
	oauthScope = "agent.default"
	audience   = "agent-backend"

	// signSalt / signSuffix 是 MiniMax Code 客户端给签到请求签名用的固定常量，
	// 不是凭证：x-signature = md5(秒 + salt + body)，yy = md5(encodeURIComponent(url) + "_" + body + md5(ms) + suffix)。
	signSalt   = "I*7Cf%WZ#S&%1RlZJ&C2"
	signSuffix = "ooui"

	// 客户端指纹，与 Code 客户端保持一致。mcodeVer 跟随 MiniMax Code 的版本。
	desktopUA = "MiniMaxAgent"
	mcodeVer  = "0.9.1"
)

type site struct {
	account string
	llm     string
	cloud   string
}

func siteFor(region string) site {
	if strings.EqualFold(region, "global") {
		return site{
			account: "https://account.minimax.io",
			llm:     "https://code.minimax.io/mavis/api/v1/llm/v1",
			cloud:   "https://code.minimax.io/minimax-cloud/api/v1",
		}
	}
	return site{
		account: "https://account.minimax.cn",
		llm:     "https://code.minimax.cn/mavis/api/v1/llm/v1",
		cloud:   "https://code.minimax.cn/minimax-cloud/api/v1",
	}
}

var httpClient = &http.Client{Transport: hostTransport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func requestTimeout() time.Duration { return 90 * time.Second }

// ---------------------------------------------------------------- OAuth

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Error        string `json:"error"`
}

type deviceCodeResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int64  `json:"expires_in"`
	Interval                int64  `json:"interval"`
}

func pkcePair() (verifier, challenge string, err error) {
	buf := make([]byte, 32)
	if _, errRead := rand.Read(buf); errRead != nil {
		return "", "", errRead
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func startDeviceCode(ctx context.Context, region string) (*deviceCodeResponse, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	verifier, challenge, errPKCE := pkcePair()
	if errPKCE != nil {
		return nil, "", errPKCE
	}
	body, _ := json.Marshal(map[string]any{
		"client_id":             clientID,
		"code_challenge":        challenge,
		"code_challenge_method": "S256",
		"scope":                 oauthScope,
		"audience":              audience,
	})
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, siteFor(region).account+"/oauth2/device/code", bytes.NewReader(body))
	if errReq != nil {
		return nil, "", errReq
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, errDo := httpClient.Do(req)
	if errDo != nil {
		return nil, "", errDo
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("device code HTTP %d", resp.StatusCode)
	}
	var out deviceCodeResponse
	if errUnmarshal := json.Unmarshal(raw, &out); errUnmarshal != nil {
		return nil, "", fmt.Errorf("decode device code: %w", errUnmarshal)
	}
	if out.DeviceCode == "" {
		return nil, "", errors.New("device code response missing device_code")
	}
	return &out, verifier, nil
}

func pollDeviceToken(ctx context.Context, region, deviceCode, verifier string) (*tokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	form.Set("device_code", deviceCode)
	form.Set("client_id", clientID)
	form.Set("code_verifier", verifier)

	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, siteFor(region).account+"/oauth2/token", strings.NewReader(form.Encode()))
	if errReq != nil {
		return nil, errReq
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, errDo := httpClient.Do(req)
	if errDo != nil {
		return nil, errPollRetry
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout {
		return nil, errPollRetry
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, errPollRetry
	}
	var out tokenResponse
	decodeErr := json.Unmarshal(raw, &out)
	if resp.StatusCode == http.StatusTooManyRequests && (decodeErr != nil || out.Error != "slow_down") {
		return nil, errPollRetry
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("invalid token response (HTTP %d)", resp.StatusCode)
	}
	switch out.Error {
	case "authorization_pending":
		return nil, errPollPending
	case "slow_down":
		return nil, errPollSlowDown
	case "temporarily_unavailable", "server_error":
		return nil, errPollRetry
	case "access_denied", "expired_token", "invalid_grant":
		return nil, fmt.Errorf("device authorization failed: %s", out.Error)
	}
	if resp.StatusCode != http.StatusOK || out.Error != "" || strings.TrimSpace(out.AccessToken) == "" {
		return nil, fmt.Errorf("device authorization failed (HTTP %d)", resp.StatusCode)
	}
	return &out, nil
}

var (
	errPollPending  = errors.New("device authorization pending")
	errPollSlowDown = errors.New("device authorization slow down")
	errPollRetry    = errors.New("device authorization temporarily unavailable")
)

func refreshAccessToken(ctx context.Context, region, refreshToken string) (*tokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", clientID)
	form.Set("scope", oauthScope)
	form.Set("audience", audience)

	body := form.Encode()
	// 换 token 是账号能不能续命的唯一入口，而宿主对「看起来像 401 的刷新失败」会把凭据
	// 永久摘出轮询池（见 auth.go:handleAuthRefresh 的注释）。刚连上新网络时 DNS/链路
	// 常常要几百毫秒到几秒才就绪，所以这里只为**传输层错误**做有界重试；
	// 服务端给出明确状态码就不再重试，避免把真拒绝掩盖成抖动。
	delays := []time.Duration{0, 2 * time.Second, 5 * time.Second}
	var lastErr error
	for _, delay := range delays {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		out, errDo := doTokenRefresh(ctx, region, body)
		if errDo == nil {
			return out, nil
		}
		lastErr = errDo
		var httpErr *refreshHTTPError
		if errors.As(errDo, &httpErr) {
			return nil, errDo
		}
	}
	return nil, lastErr
}

// CPA 会从错误文本识别失效凭证。只传递明确的 OAuth 拒绝，
// 避免网关错误页中的 “401 Unauthorized” 误停刷新或泄露响应内容。
type refreshHTTPError struct {
	status     int
	oauthError string
}

func (e *refreshHTTPError) Error() string {
	if (e.status == http.StatusBadRequest || e.status == http.StatusUnauthorized) && e.oauthError == "invalid_grant" {
		return fmt.Sprintf("minimax refresh status %d: invalid_grant", e.status)
	}
	return fmt.Sprintf("minimax refresh failed (http %d)", e.status)
}

func doTokenRefresh(ctx context.Context, region, form string) (*tokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, siteFor(region).account+"/oauth2/token", strings.NewReader(form))
	if errReq != nil {
		return nil, errReq
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, errDo := httpClient.Do(req)
	if errDo != nil {
		return nil, errDo
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out tokenResponse
	if err != nil || json.Unmarshal(raw, &out) != nil {
		return nil, &refreshHTTPError{status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK || out.Error != "" || strings.TrimSpace(out.AccessToken) == "" {
		return nil, &refreshHTTPError{status: resp.StatusCode, oauthError: out.Error}
	}
	return &out, nil
}

// ---------------------------------------------------------------- 对话

// messagesURL 返回 Anthropic Messages 端点。
func messagesURL(region string) string { return siteFor(region).llm + "/messages" }

// countTokensURL 返回 Anthropic Messages Count Tokens 端点。
func countTokensURL(region string) string { return messagesURL(region) + "/count_tokens" }

// 只继承 MCode 的会话上下文与客户端的能力协商头（anthropic-beta）。
// 网关凭证和客户端身份由插件设置。
func newMavisLLMRequest(ctx context.Context, endpoint, token, accept string, payload []byte, headers http.Header) (*http.Request, error) {
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if errReq != nil {
		return nil, errReq
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-api-key", "sk-xxx")
	req.Header.Set("User-Agent", desktopUA)
	req.Header.Set("X-Mavis-Agent-Id", "main")
	_, offsetSec := time.Now().Zone()
	req.Header.Set("X-Mavis-Timezone-Offset", strconv.Itoa(offsetSec))
	// anthropic-beta 是 Anthropic Messages 的能力协商头（例如 1M 上下文的
	// context-1m-2025-08-07）。此前不在白名单里，客户端想开 1M 等能力会被静默丢弃。
	for _, key := range []string{"X-Mavis-Session-Id", "X-Mavis-Turn-Id", "X-Mavis-Turn-Phase", "X-Mavis-Agent-Id", "X-Mavis-Timezone-Offset", "Anthropic-Beta"} {
		if value := headers.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	return req, nil
}

// ---------------------------------------------------------------- 签到

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// orderedQuery 按给定顺序拼接查询串。签名与请求共用同一份字符串。
func orderedQuery(pairs [][2]string) string {
	var b strings.Builder
	for i, kv := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(kv[0]))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(kv[1]))
	}
	return b.String()
}

// osName 对应 Node 的 process.platform，官方客户端按运行平台上报。
func osName() string {
	if runtime.GOOS == "windows" {
		return "win32"
	}
	return runtime.GOOS
}

// signinQuery 复刻 Code 客户端签到请求的查询串，字段与顺序保持一致。
func signinQuery(region, realUserID string, nowMS int64) string {
	_, offsetSec := time.Now().Zone()
	lang := langFor(region)
	return orderedQuery([][2]string{
		{"device_platform", "web"},
		{"biz_id", "3"},
		{"app_id", "3001"},
		{"version_code", "22201"},
		{"is_desktop", "1"},
		{"desktop_version", mcodeVer},
		{"unix", strconv.FormatInt(nowMS, 10)},
		{"timezone_offset", strconv.Itoa(offsetSec)},
		{"sys_language", lang},
		{"lang", lang},
		{"device_id", "0"},
		{"os_name", osName()},
		{"browser_name", "mcode"},
		{"user_id", realUserID},
		{"client", "mcode"},
	})
}

func langFor(region string) string {
	if strings.EqualFold(region, "global") {
		return "en"
	}
	return "zh"
}

// claimCheckin 直接调用 claim。claim 才是权威且幂等（claim_result=1 本次领到、=2 今日已领）；
// /signin/status 需要 timezone_id 参数，缺了会直接返回 1406010011 invalid timezone_id，
// 所以插件不依赖它拿连签面板。
func claimCheckin(ctx context.Context, st storage) (map[string]any, error) {
	account, err := fetchAccountIdentity(ctx, st)
	if err != nil {
		return nil, err
	}
	nowMS := time.Now().UnixMilli()
	full := siteFor(st.Region).cloud + "/signin/claim?" + signinQuery(st.Region, account.AccountID, nowMS)
	sec := nowMS / 1000
	body := "{}"

	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, full, strings.NewReader(body))
	if errReq != nil {
		return nil, errReq
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MiniMaxCode")
	req.Header.Set("Authorization", "Bearer "+st.AccessToken)
	req.Header.Set("x-timestamp", strconv.FormatInt(sec, 10))
	req.Header.Set("x-signature", md5Hex(strconv.FormatInt(sec, 10)+signSalt+body))
	req.Header.Set("yy", md5Hex(url.QueryEscape(req.URL.RequestURI())+"_"+body+md5Hex(strconv.FormatInt(nowMS, 10))+signSuffix))

	resp, errDo := httpClient.Do(req)
	if errDo != nil {
		return nil, errDo
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("checkin HTTP %d", resp.StatusCode)
	}
	var out map[string]any
	if errUnmarshal := json.Unmarshal(raw, &out); errUnmarshal != nil {
		return nil, fmt.Errorf("decode checkin: %w", errUnmarshal)
	}
	return out, nil
}

// ---------------------------------------------------------------- 小工具

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------- 错误分类

// anthropicErrorType 把上游 HTTP 状态映射成 Anthropic 的 error.type，
// 宿主的 claudeErrorDetailFromText 会解析这段 JSON 并原样透给客户端。
func anthropicErrorType(status int) string {
	switch status {
	case 400:
		return "invalid_request_error"
	case 401:
		return "authentication_error"
	case 402:
		return "billing_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 413:
		return "request_too_large"
	case 429:
		return "rate_limit_error"
	case 504:
		return "timeout_error"
	case 529:
		return "overloaded_error"
	default:
		if status >= 500 {
			return "api_error"
		}
		return "invalid_request_error"
	}
}

// echoedModel 取出上游回显的 model 名。既能吃整份 JSON 响应，也能吃一行 SSE
// （"data: {…}"）；[DONE]、event: 行、空行一律返回空串。
func echoedModel(payload []byte) string {
	body := bytes.TrimSpace(payload)
	if bytes.HasPrefix(body, []byte("data:")) {
		body = bytes.TrimSpace(body[len("data:"):])
	}
	if !bytes.HasPrefix(body, []byte("{")) {
		return ""
	}
	var doc struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	return doc.Model
}

const modelMismatch = `{"error":{"type":"model_mismatch"}}`

func rejection(req executorRequest, st storage, status int, headers http.Header, body string) *envelopeError {
	detail, fields := rejectionDetails(req.Model, st, status, headers, body)
	hostLog(req.HostCallbackID, "warn", "minimax upstream rejected request", fields)
	return detail
}

// 网关可能回显账号和请求内容。日志和客户端只使用已知错误类型与数字诊断字段。
func rejectionDetails(model string, st storage, status int, headers http.Header, body string) (*envelopeError, map[string]any) {
	model = redactText(model, st.AccessToken, st.RefreshToken)
	var info struct {
		Code  int
		Error struct{ Type string }
		Base  struct {
			Status int `json:"status_code"`
		} `json:"base_resp"`
	}
	_ = json.Unmarshal([]byte(body), &info)
	if status == 502 {
		switch info.Error.Type {
		case "authentication_error":
			status = 401
		case "rate_limit_error":
			status = 429
		case "invalid_request_error":
			status = 400
		case "overloaded_error":
			status = 503
		}
	}
	code := "upstream_error"
	switch status {
	case 400, 413, 422:
		code = "request_scoped"
	case 429:
		switch info.Base.Status {
		case 2053, 2056, 2067, 42212:
			code = "model_quota"
		default:
			if !strings.Contains(strings.ToLower(body), "quota") {
				code = "transient_rate_limit"
			}
		}
	}
	retry := headers.Get("Retry-After")
	seconds, err := strconv.Atoi(retry)
	if err != nil {
		if until, err := http.ParseTime(retry); err == nil {
			seconds = int(time.Until(until).Round(time.Second) / time.Second)
		}
	}
	seconds = max(0, seconds)
	business := info.Base.Status
	if business == 0 {
		business = info.Code
	}
	kind := info.Error.Type
	switch kind {
	case "authentication_error", "rate_limit_error", "invalid_request_error", "overloaded_error", "api_error", "permission_error", "billing_error", "not_found_error", "request_too_large", "timeout_error", "model_mismatch":
	default:
		kind = anthropicErrorType(status)
	}
	fields := map[string]any{"status": status, "model": model, "error_type": kind, "business_code": business, "retry_after_seconds": seconds}
	message := fmt.Sprintf("minimax upstream status %d: %s", status, kind)
	if business != 0 {
		message += fmt.Sprintf(" (code %d)", business)
	}
	payload, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": anthropicErrorType(status), "message": message}})
	return &envelopeError{Code: code, HTTPStatus: status, RetryAfterSeconds: seconds, Message: string(payload)}, fields
}
