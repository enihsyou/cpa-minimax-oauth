package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCountTokensUpstream(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	var gotURL, gotAuth, gotAPIKey, gotUA, gotAgent, gotVersion string
	var gotBody map[string]any
	httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Mavis-Session-Id") != "client-session" {
			t.Fatal("missing session ID")
		}
		gotURL = r.URL.String()
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("x-api-key")
		gotUA = r.Header.Get("User-Agent")
		gotAgent = r.Header.Get("X-Mavis-Agent-Id")
		gotVersion = r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Session-Id": {"upstream-session"}}, Body: io.NopCloser(strings.NewReader(`{"input_tokens":431}`))}, nil
	})}
	req, _ := json.Marshal(executorRequest{
		Model:       "MiniMax-M4",
		Headers:     http.Header{"X-Mavis-Session-Id": {"client-session"}},
		StorageJSON: encodeStorage(storage{Region: "cn", AccessToken: "tok-1"}),
		Payload: []byte(`{
			"messages":[{"role":"user","content":"hello"}],
			"system":"be concise",
			"max_tokens":1024,
			"temperature":0.7,
			"output_config":{"effort":"high"},
			"thinking":{"type":"enabled","budget_tokens":1024},
			"tool_choice":{"type":"auto"},
			"tools":[{"name":"read","description":"file","input_schema":{"type":"object"},"eager_input_streaming":true}]
		}`),
	})
	res, err := handleExecutorCountTokens(req)
	if err != nil {
		t.Fatal(err)
	}
	if http.Header(res.(executorResponse).Headers).Get("X-Session-Id") != "upstream-session" {
		t.Fatal("missing upstream session ID")
	}
	var got map[string]int
	if err := json.Unmarshal(res.(executorResponse).Payload, &got); err != nil || got["input_tokens"] != 431 {
		t.Fatalf("got %v err %v", got, err)
	}
	if gotURL != "https://code.minimax.cn/mavis/api/v1/llm/v1/messages/count_tokens" {
		t.Fatalf("unexpected url: %s", gotURL)
	}
	if gotAuth != "Bearer tok-1" || gotAPIKey != "sk-xxx" || gotUA != desktopUA || gotAgent != "main" || gotVersion != "2023-06-01" {
		t.Fatalf("unexpected headers: auth=%q key=%q ua=%q agent=%q ver=%q", gotAuth, gotAPIKey, gotUA, gotAgent, gotVersion)
	}
	if gotBody["model"] != "MiniMax-M4" || gotBody["stream"] != false {
		t.Fatalf("unexpected model/stream: %+v", gotBody)
	}
	for _, forbidden := range []string{"max_tokens", "temperature", "output_config"} {
		if _, exists := gotBody[forbidden]; exists {
			t.Fatalf("expected %s to be stripped: %+v", forbidden, gotBody)
		}
	}
	sys, ok := gotBody["system"].([]any)
	if !ok || len(sys) != 1 || sys[0].(map[string]any)["text"] != "be concise" {
		t.Fatalf("string system not normalized: %+v", gotBody["system"])
	}
	tools := gotBody["tools"].([]any)
	if _, exists := tools[0].(map[string]any)["eager_input_streaming"]; exists {
		t.Fatalf("eager_input_streaming not stripped: %+v", tools[0])
	}
	if gotBody["thinking"] == nil || gotBody["tool_choice"] == nil {
		t.Fatalf("thinking/tool_choice dropped: %+v", gotBody)
	}
}

func TestCountTokensUnexpectedReturnsZero(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	validStorage := encodeStorage(storage{Region: "global", AccessToken: "tok-2"})
	validPayload := []byte(`{"model":"MiniMax-M4","messages":[{"role":"user","content":"hi"}]}`)
	for _, tc := range []struct {
		name      string
		req       executorRequest
		roundTrip func(*http.Request) (*http.Response, error)
	}{
		{"missing storage", executorRequest{Payload: validPayload}, nil},
		{"bad payload", executorRequest{StorageJSON: validStorage, Payload: []byte("{")}, nil},
		{"transport error", executorRequest{StorageJSON: validStorage, Payload: validPayload}, func(*http.Request) (*http.Response, error) {
			return nil, errors.New("timeout")
		}},
		{"upstream 404", executorRequest{StorageJSON: validStorage, Payload: validPayload}, func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "code.minimax.io" {
				t.Errorf("wrong region host: %s", r.URL.Host)
			}
			return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
		}},
		{"invalid json", executorRequest{StorageJSON: validStorage, Payload: validPayload}, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("not-json"))}, nil
		}},
		{"negative tokens", executorRequest{StorageJSON: validStorage, Payload: validPayload}, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"input_tokens":-1}`))}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.roundTrip != nil {
				httpClient = &http.Client{Transport: quotaTransport(tc.roundTrip)}
			}
			raw, _ := json.Marshal(tc.req)
			res, err := handleExecutorCountTokens(raw)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var got map[string]int
			if err := json.Unmarshal(res.(executorResponse).Payload, &got); err != nil || got["input_tokens"] != 0 {
				t.Fatalf("expected 0, got %v err %v", got, err)
			}
		})
	}
}
