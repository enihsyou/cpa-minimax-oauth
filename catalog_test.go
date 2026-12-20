package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAccountCatalog(t *testing.T) {
	old := httpClient
	catalogs.Clear()
	defer func() { httpClient = old; catalogs.Clear() }()
	calls := 0
	httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "agent.minimax.io" || r.URL.Query().Get("region") != "en" || r.URL.Path != "/mavis/api/v1/models" || r.Header.Get("X-Mavis-Agent-Id") != "main" {
			t.Error("wrong discovery request")
		}
		if r.Header.Get("Authorization") != "Bearer first" {
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ttlSeconds":60,"providers":[{"providerId":"minimax","config":{"model_order":["DeepSeek-Flash","DeepSeek-Flash"],"models":{
 "DeepSeek-Flash":{"name":"DeepSeek-Flash-1214","limit":{"context":400000,"output":393216},"context_window_options":[400000,1000000],"effort_options":["default","low","high"],"thinking_config":{"mode":"forced_on"}},
 "New":{"limit":{"context":512000,"output":10000},"context_window_options":[512000,1000000],"thinking_config":{"mode":"switchable"}},
 "Off":{"enabled":false},"Vision":{"modalities":{"output":["video"]}},"Music":{}
 }}}]}`))}, nil
	})}
	for range 2 {
		models := modelsForAccount(context.Background(), storage{Region: "global", AccessToken: "first"})
		if len(models) != 2 || models[0].ID != "DeepSeek-Flash" || models[0].DisplayName != "DeepSeek-Flash-1214" || models[0].ContextLength != 1000000 || models[0].MaxCompletionTokens != 393216 || models[0].Thinking == nil || strings.Join(models[0].Thinking.Levels, ",") != "low,high" || models[1].ContextLength != 1000000 || !models[1].Thinking.ZeroAllowed {
			t.Fatalf("bad catalog: %+v", models)
		}
	}
	if len(modelsForAccount(context.Background(), storage{Region: "global", AccessToken: "second"})) != len(modelSpecs) || calls != 2 {
		t.Fatal("account isolation or fallback failed")
	}
}
