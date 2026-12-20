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
	if auth.FileName != "minimax-123-alice-m-plan-build.json" || auth.ID != auth.FileName || auth.Label != "Alice (123) · M Plan Build" {
		t.Fatalf("unexpected identity %s %s %s", auth.FileName, auth.ID, auth.Label)
	}

	user = `{"user_info":{"real_user_id":"456","user_name":"小明 / ../ A"}}`
	plan = `{"statusInfo":{"code":1}}`
	if got := login(); got.FileName != "minimax-456-小明-a.json" {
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
