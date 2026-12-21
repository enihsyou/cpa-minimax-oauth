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
	if r.Identifier != "minimax-code" || len(r.Providers) != 1 || r.Providers[0] != "minimax" || len(r.Entries) != 2 || r.Entries[0].Identifier != r.Identifier || r.Entries[0].Name != "MiniMax Code OAuth" || r.Entries[1].Identifier != "minimax-code-global" || r.Entries[1].Name != "MiniMax Code Global OAuth" {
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
