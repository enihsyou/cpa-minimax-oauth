package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestLoginIdentity(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	user := `{"data":{"userInfo":{"realUserID":"123","name":"Old","subUserName":"Alice","email":"private@example.com"}}}`
	plan := `{"has_token_plan":true,"subscription_type":"mplan","token_plan_tier":"Build"}`
	httpClient = &http.Client{Transport: quotaTransport(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/oauth2/token":
			body = `{"access_token":"test-access","refresh_token":"test-refresh"}`
		case "/v1/api/user/info":
			if _, ok := req.Context().Deadline(); !ok {
				t.Fatal("unbounded identity lookup")
			}
			body = user
		case "/matrix/api/v1/user/get_user_extra_info":
			body = `{"workspaces":[{"workspace_type":0,"workspace_id":123}]}`
		case "/matrix/api/v1/commerce/get_membership_info":
			body = plan
		default:
			t.Fatalf("unexpected request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	login := func() authData {
		t.Helper()
		savePendingLogin("state", &pendingLogin{Region: "cn", ExpiresAt: time.Now().Add(time.Minute)})
		v, err := handleAuthLoginPoll(context.Background(), []byte(`{"State":"state"}`))
		if err != nil || v.(authLoginPollResponse).Status != "success" {
			t.Fatalf("login failed: %v", err)
		}
		return v.(authLoginPollResponse).Auth
	}
	auth := login()
	if _, present := auth.Metadata["uid"]; present || strings.Contains(string(auth.StorageJSON), `"uid"`) {
		t.Fatal("login wrote a missing UID")
	}
	if got := buildAuthData(storage{UID: "existing"}).Metadata["uid"]; got != "existing" {
		t.Fatal("lost existing UID")
	}
	if !regexp.MustCompile(`^minimax-[a-f0-9]{16}-m-plan-build\.json$`).MatchString(auth.FileName) || auth.ID != auth.FileName || auth.Label != "Alice" || auth.Attributes["account_email"] != "Alice" {
		t.Fatalf("unexpected identity %s %s %s", auth.FileName, auth.ID, auth.Label)
	}

	cn, _ := loginIdentity("cn", membership{AccountID: "123", AccountName: "Bob"})
	global, _ := loginIdentity("global", membership{AccountID: "123"})
	if strings.Replace(auth.FileName, "-m-plan-build", "", 1) != cn || cn == global {
		t.Fatal("fingerprint must depend only on region and account ID")
	}
	if got := buildAuthData(storage{Label: "Alice (123) · M Plan Build"}); got.Attributes["account_email"] != "Alice" {
		t.Fatal("legacy display name exposed account details")
	}
	user = `{"user_info":{"real_user_id":"456","user_name":"小明 / ../ A"}}`
	plan = `{"statusInfo":{"code":1}}`
	if got := login(); got.Label != "小明 / ../ A" || got.FileName == cn || strings.ContainsAny(got.FileName, "/小明") {
		t.Fatalf("partial identity %s", got.FileName)
	}
	user = `{}`
	if a, b := login(), login(); a.FileName == b.FileName || strings.Contains(a.FileName+a.Label, "test-") {
		t.Fatal("missing identity reused a file or exposed a token")
	}

	for _, filename := range []string{auth.FileName, "minimax-code-MiniMax-Code.json"} {
		parse, _ := json.Marshal(authParseRequest{FileName: filename, RawJSON: auth.StorageJSON})
		v, err := handleAuthParse(parse)
		if err != nil {
			t.Fatal(err)
		}
		parsed := v.(authParseResponse).Auth
		if parsed.ID != filename || parsed.FileName != filename || parsed.Label != auth.Label {
			t.Fatal("parse changed identity")
		}
		refresh, _ := json.Marshal(authRefreshRequest{AuthID: parsed.ID, StorageJSON: parsed.StorageJSON})
		v, err = handleAuthRefresh(context.Background(), refresh)
		if err != nil {
			t.Fatal(err)
		}
		refreshed := v.(authRefreshResponse).Auth
		if refreshed.ID != filename || firstNonEmpty(refreshed.FileName, parsed.FileName) != filename || refreshed.Label != parsed.Label {
			t.Fatal("refresh changed identity")
		}
	}
}

func TestDevicePollSessionLifetime(t *testing.T) {
	old := httpClient
	defer func() { httpClient = old; dropPendingLogin("poll") }()
	for _, tc := range []struct {
		status  int
		body    string
		pending bool
	}{
		{0, "", true}, {503, "gateway unavailable", true}, {429, "", true},
		{400, `{"error":"authorization_pending"}`, true},
		{400, `{"error":"slow_down"}`, true},
		{400, `{"error":"temporarily_unavailable"}`, true},
		{400, `{"error":"expired_token"}`, false},
		{403, `{"error":"access_denied","error_description":"private"}`, false},
		{200, `{"access_token":"bad","expires_in":"invalid"}`, false},
	} {
		session := &pendingLogin{Region: "cn", ExpiresAt: time.Now().Add(time.Minute)}
		savePendingLogin("poll", session)
		httpClient = &http.Client{Transport: quotaTransport(func(*http.Request) (*http.Response, error) {
			if tc.status == 0 {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		v, err := handleAuthLoginPoll(context.Background(), []byte(`{"state":"poll"}`))
		if err != nil {
			t.Fatal(err)
		}
		out := v.(authLoginPollResponse)
		want := "error"
		if tc.pending {
			want = "pending"
		}
		if out.Status != want || (lookupPendingLogin("poll") == session) != tc.pending || strings.Contains(out.Message, "private") {
			t.Fatalf("poll %d %s: %+v", tc.status, tc.body, out)
		}
	}
}

func TestCredentialCoolingOverride(t *testing.T) {
	if _, ok := buildAuthData(storage{}).Metadata["disable_cooling"]; ok {
		t.Fatal("unexpected credential cooling override")
	}
	for _, disabled := range []bool{true, false} {
		auth := buildAuthData(storage{DisableCooling: &disabled})
		if auth.Metadata["disable_cooling"] != disabled {
			t.Fatalf("lost disable_cooling=%t", disabled)
		}
	}
}
