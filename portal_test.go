package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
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
	if r.Identifier != "minimax-code" || len(r.Providers) != 1 || r.Providers[0] != "minimax" || len(r.Entries) != 2 || r.Entries[0].Identifier != r.Identifier || r.Entries[0].Name != "MiniMax Code" || r.Entries[1].Identifier != "minimax-code-global" || r.Entries[1].Name != "MiniMax Code Global" {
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
