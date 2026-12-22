package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAccountCatalog(t *testing.T) {
	old := httpClient
	clearCatalogs()
	defer func() { httpClient = old; clearCatalogs() }()
	calls := 0
	httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "code.minimax.io" || r.URL.Query().Get("region") != "en" || r.URL.Path != "/mavis/api/v1/models" {
			t.Error("wrong discovery request")
		}
		if r.Header.Get("X-Mavis-Agent-Id") != "" || r.Header.Get("User-Agent") != "" {
			t.Error("catalog request must not carry client headers")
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

func TestAccountCatalogExpiryAndPrune(t *testing.T) {
	oldClient, oldNow := httpClient, catalogNow
	clearCatalogs()
	t.Cleanup(func() { httpClient, catalogNow = oldClient, oldNow; clearCatalogs() })

	now := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	catalogNow = func() time.Time { return now }
	calls := 0
	httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"ttlSeconds":60,"providers":[{"providerId":"minimax","config":{"models":{"MiniMax-M4":{"limit":{"context":1000000,"output":262144}}}}}]}`)),
		}, nil
	})}

	modelsForAccount(context.Background(), storage{Region: "cn", AccessToken: "tok-old"})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	now = now.Add(59 * time.Second)
	modelsForAccount(context.Background(), storage{Region: "cn", AccessToken: "tok-old"})
	if calls != 1 {
		t.Fatalf("expected cache hit before expiry, calls = %d", calls)
	}
	now = now.Add(time.Second)
	modelsForAccount(context.Background(), storage{Region: "cn", AccessToken: "tok-new"})
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	catalogMu.Lock()
	remaining := len(catalogs)
	catalogMu.Unlock()
	if remaining != 1 {
		t.Fatalf("expired token entry was not pruned, len(catalogs) = %d", remaining)
	}
}

func TestCatalogFallbackLogs(t *testing.T) {
	oldClient, oldLog := httpClient, hostLog
	clearCatalogs()
	t.Cleanup(func() { httpClient, hostLog = oldClient, oldLog; clearCatalogs() })
	type logEntry struct {
		callback, level, msg string
		fields               map[string]any
	}
	var entries []logEntry
	hostLog = func(callbackID, level, message string, fields map[string]any) {
		entries = append(entries, logEntry{callbackID, level, message, fields})
	}
	ctx := context.WithValue(context.Background(), callbackKey{}, "cb-1")
	for _, tc := range []struct {
		name, token, reason string
		status              int
		roundTrip           func(*http.Request) (*http.Response, error)
	}{
		{"transport error", "secret-1", "request_failed", 0, func(*http.Request) (*http.Response, error) { return nil, errors.New("dial failed") }},
		{"non-200", "secret-2", "http_status", 503, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("secret-body"))}, nil
		}},
		{"invalid json", "secret-3", "decode_failed", 200, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{bad"))}, nil
		}},
		{"missing provider", "secret-4", "provider_missing", 200, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"providers":[{"providerId":"other"}]}`))}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries = nil
			httpClient = &http.Client{Transport: quotaTransport(tc.roundTrip)}
			models := modelsForAccount(ctx, storage{Region: "cn", AccessToken: tc.token})
			if len(models) != len(modelSpecs) {
				t.Fatalf("expected fallback models, got %d", len(models))
			}
			if len(entries) != 1 {
				t.Fatalf("expected 1 log entry, got %d", len(entries))
			}
			e := entries[0]
			if e.callback != "cb-1" || e.level != "warn" || e.fields["reason"] != tc.reason || e.fields["status"] != tc.status || e.fields["region"] != "cn" {
				t.Fatalf("unexpected log: %+v", e)
			}
			if strings.Contains(e.msg, tc.token) || strings.Contains(e.msg, "secret-body") {
				t.Fatalf("log leaked secret: %s", e.msg)
			}
		})
	}
}
