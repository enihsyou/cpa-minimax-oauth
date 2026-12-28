package main

import (
	"context"
	"net/http"
	"testing"
)

// TestMavisRequestForwardsAnthropicBeta 钉住客户端能力协商头透传：
// anthropic-beta（例如 1M 上下文的 context-1m-2025-08-07）必须原样带给上游，
// 否则客户端永远无法开启需要 beta 的能力。
func TestMavisRequestForwardsAnthropicBeta(t *testing.T) {
	req, err := newMavisLLMRequest(
		context.Background(),
		"https://example.invalid/v1/messages",
		"tok",
		"application/json",
		[]byte(`{"model":"DeepSeek-Flash"}`),
		http.Header{
			"Anthropic-Beta":     {"context-1m-2025-08-07"},
			"X-Mavis-Session-Id": {"client-session"},
		},
	)
	if err != nil {
		t.Fatalf("newMavisLLMRequest: %v", err)
	}
	if got := req.Header.Get("Anthropic-Beta"); got != "context-1m-2025-08-07" {
		t.Errorf("anthropic-beta = %q, want context-1m-2025-08-07", got)
	}
	// 既有会话头仍透传（回归）。
	if got := req.Header.Get("X-Mavis-Session-Id"); got != "client-session" {
		t.Errorf("x-mavis-session-id = %q, want client-session", got)
	}
	// 插件仍钉死自己的 anthropic-version，不受客户端影响。
	if got := req.Header.Get("anthropic-version"); got != "2023-06-01" {
		t.Errorf("anthropic-version = %q, want 2023-06-01", got)
	}
}

// TestMavisRequestOmitsAbsentBeta 客户端没带 anthropic-beta 时不得凭空写入。
func TestMavisRequestOmitsAbsentBeta(t *testing.T) {
	req, err := newMavisLLMRequest(
		context.Background(),
		"https://example.invalid/v1/messages",
		"tok",
		"application/json",
		[]byte(`{"model":"MiniMax-M4"}`),
		http.Header{},
	)
	if err != nil {
		t.Fatalf("newMavisLLMRequest: %v", err)
	}
	if got := req.Header.Get("Anthropic-Beta"); got != "" {
		t.Errorf("anthropic-beta = %q, want empty when client sent none", got)
	}
}
