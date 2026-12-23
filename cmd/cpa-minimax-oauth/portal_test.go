package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestOAuthPortal(t *testing.T) {
	raw, err := handleMethod("auth.identifier", nil)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct {
			Identifier string
			Providers  []string `json:"credential_providers"`
			Entries    []struct{ Identifier, Name string }
		}
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	r := resp.Result
	if r.Identifier != "minimax-code" || len(r.Providers) != 1 || r.Providers[0] != "minimax" || len(r.Entries) != 2 || r.Entries[0].Identifier != r.Identifier || r.Entries[0].Name != "MiniMax Code OAuth" || r.Entries[1].Identifier != "minimax-code-global" || r.Entries[1].Name != "MiniMax Code 国际版 OAuth" {
		t.Fatalf("unexpected portal: %s", raw)
	}
}

func TestLoginSite(t *testing.T) {
	old := httpClient
	defer func() { httpClient = old }()
	for id, host := range map[string]string{portalCN: "account.minimax.cn", portalGlobal: "account.minimax.io"} {
		httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != host {
				t.Errorf("wrong login host: %s", r.URL.Host)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"device_code":"test","user_code":"test","verification_uri":"https://example.org","expires_in":300}`))}, nil
		})}
		raw, _ := json.Marshal(authLoginStartRequest{Provider: id})
		result, err := handleAuthLoginStart(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		login := result.(authLoginStartResponse)
		defer dropPendingLogin(login.State)
		raw, _ = json.Marshal(authParseRequest{FileName: "saved.json", RawJSON: encodeStorage(storage{AccessToken: "test", Region: lookupPendingLogin(login.State).Region})})
		parsed, err := handleAuthParse(raw)
		if err != nil || parsed.(authParseResponse).Auth.Attributes["oauth_provider"] != id {
			t.Fatal("lost portal on reload")
		}
		if login.Provider != id || siteFor(lookupPendingLogin(login.State).Region).account != "https://"+host {
			t.Fatal("login state lost portal")
		}
	}
}

func TestModelCatalogByLoginAndCredential(t *testing.T) {
	raw, err := handleMethod(methodModelStatic, nil)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Result struct{ Registrations []modelResponse }
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	got := response.Result.Registrations
	if len(got) != 3 {
		t.Fatalf("catalog count: %d", len(got))
	}
	models := pluginModels()
	for i, name := range []string{providerKey, portalCN, portalGlobal} {
		if got[i].Provider != name || len(got[i].Models) != len(models) {
			t.Fatalf("invalid catalog for %s", name)
		}
		for j, model := range models {
			if got[i].Models[j].ID != model.ID {
				t.Fatalf("unexpected model for %s: %s", name, got[i].Models[j].ID)
			}
		}
	}
}

func TestForeignCredentialHasNoMiniMaxModels(t *testing.T) {
	for _, raw := range []string{`{"access_token":"other"}`, `{"type":"other","access_token":"other"}`} {
		req, _ := json.Marshal(authParseRequest{RawJSON: []byte(raw)})
		result, err := handleAuthParse(req)
		if err != nil || result.(authParseResponse).Handled {
			t.Fatal("claimed foreign credential")
		}
		req, _ = json.Marshal(authModelRequest{StorageJSON: []byte(raw)})
		data, err := handleMethod(methodModelForAuth, req)
		var resp struct{ Result modelResponse }
		if err != nil || json.Unmarshal(data, &resp) != nil || len(resp.Result.Models) != 0 || resp.Result.Provider != "" {
			t.Fatal("published models for foreign credential")
		}
	}
}

func TestRegistrationContract(t *testing.T) {
	defer stopCheckinScheduler()
	raw, err := handleMethod(methodPluginRegister, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rpc struct {
		OK     bool         `json:"ok"`
		Result registration `json:"result"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil {
		t.Fatal(err)
	}
	r := rpc.Result
	if !rpc.OK || r.SchemaVersion != 11 || r.Metadata.Name != "MiniMax OAuth" {
		t.Fatalf("unexpected registration: ok=%v schema=%d name=%s", rpc.OK, r.SchemaVersion, r.Metadata.Name)
	}
	c := r.Capabilities
	if !c.AuthProvider || !c.ModelProvider || !c.QuotaProvider || !c.Executor || c.ExecutorModelScope != "both" {
		t.Fatalf("unexpected capabilities: %+v", c)
	}
}

func TestLoginPollThrottleAndIdempotency(t *testing.T) {
	lifecycle.activate()
	oldTTL := completedLoginTTL
	completedLoginTTL = 100 * time.Millisecond
	t.Cleanup(func() { completedLoginTTL = oldTTL })
	var responded time.Time
	old := httpClient
	t.Cleanup(func() { httpClient = old })

	tokenCalls := 0
	responses := []string{
		`{"error":"authorization_pending"}`,
		`{"error":"slow_down"}`,
		`{"access_token":"tok-new","refresh_token":"ref-new","expires_in":3600}`,
	}
	httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/oauth2/device/code":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"device_code":"dev-1","user_code":"ABCD","verification_uri":"https://example.org","expires_in":300,"interval":5}`))}, nil
		case "/oauth2/token":
			idx := min(tokenCalls, len(responses)-1)
			tokenCalls++
			status := 400
			if idx == 1 {
				status = 429
			}
			responded = time.Now()
			if strings.Contains(responses[idx], "access_token") {
				status = 200
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(responses[idx]))}, nil
		default:
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	})}

	startRaw, _ := json.Marshal(authLoginStartRequest{Provider: portalCN})
	startRes, err := handleAuthLoginStart(context.Background(), startRaw)
	if err != nil {
		t.Fatal(err)
	}
	state := startRes.(authLoginStartResponse).State
	t.Cleanup(func() { dropPendingLogin(state) })

	pollReq, _ := json.Marshal(authLoginPollRequest{Provider: portalCN, State: state})
	// 第 1 次轮询命中上游 pending。
	res1, err := handleAuthLoginPoll(context.Background(), pollReq)
	if err != nil || res1.(authLoginPollResponse).Status != "pending" || tokenCalls != 1 {
		t.Fatalf("poll 1: %+v %v calls=%d", res1, err, tokenCalls)
	}
	// 间隔未到，第 2 次轮询直接本地节流返回 pending。
	res2, err := handleAuthLoginPoll(context.Background(), pollReq)
	if err != nil || res2.(authLoginPollResponse).Status != "pending" || tokenCalls != 1 {
		t.Fatalf("poll 2 should be throttled: %+v %v calls=%d", res2, err, tokenCalls)
	}
	// 放行时间窗口，收到 slow_down 后间隔应自动增加 5 秒。
	session := lookupPendingLogin(state)
	session.NextPoll = time.Time{}
	res3, err := handleAuthLoginPoll(context.Background(), pollReq)
	if err != nil || res3.(authLoginPollResponse).Status != "pending" || tokenCalls != 2 || session.Interval != 10*time.Second || session.NextPoll.Before(responded.Add(10*time.Second)) {
		t.Fatalf("poll 3 slow_down: %+v %v calls=%d interval=%v", res3, err, tokenCalls, session.Interval)
	}
	// 放行时间窗口，完成授权后应擦除临时密钥并缓存终态。
	session.NextPoll = time.Time{}
	res4, err := handleAuthLoginPoll(context.Background(), pollReq)
	poll4 := res4.(authLoginPollResponse)
	if err != nil || poll4.Status != "success" || tokenCalls != 3 || session.DeviceCode != "" || session.Verifier != "" {
		t.Fatalf("poll 4 success: %+v %v calls=%d", poll4, err, tokenCalls)
	}
	// 重复轮询已完成会话应幂等返回相同结果且不再请求上游。
	res5, err := handleAuthLoginPoll(context.Background(), pollReq)
	poll5 := res5.(authLoginPollResponse)
	if err != nil || poll5.Status != "success" || poll5.Auth.ID != poll4.Auth.ID || tokenCalls != 3 {
		t.Fatalf("poll 5 idempotent: %+v %v calls=%d", poll5, err, tokenCalls)
	}

	// 直接检查缓存，避免查询函数顺手清理过期会话而掩盖缺陷。
	deadline := time.Now().Add(2 * time.Second)
	for {
		loginMu.Lock()
		_, present := pendingLogins[state]
		loginMu.Unlock()
		if !present {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("completed login retained without further polling")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
