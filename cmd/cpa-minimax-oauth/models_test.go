package main

import (
	"slices"
	"testing"
)

func TestFallbackCatalogAndRequestedModel(t *testing.T) {
	models := pluginModels()
	cases := []struct {
		id              string
		context, maxOut int64
	}{
		{"MiniMax-M4", 1000000, 262144},
		{"DeepSeek-Flash", 1000000, 393216},
		{"MiniMax-M3.1-Flash", 1000000, 512000},
		{"MiniMax-M3", 1000000, 512000},
	}
	if len(models) != len(cases) {
		t.Fatalf("got %d models, want %d", len(models), len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			i := slices.IndexFunc(models, func(m modelInfo) bool { return m.ID == tc.id })
			if i < 0 {
				t.Fatal("model missing from fallback catalog")
			}
			m := models[i]
			if m.Type != "minimax" || !slices.Equal(m.SupportedGenerationMethods, []string{"chat"}) {
				t.Fatalf("unexpected type or methods: %+v", m)
			}
			if m.Name != tc.id || m.ContextLength != tc.context || m.InputTokenLimit != tc.context || m.MaxCompletionTokens != tc.maxOut || m.OutputTokenLimit != tc.maxOut {
				t.Fatalf("unexpected model metadata: %+v", m)
			}
		})
	}
	if got := requestedModel([]byte(`{"model":"DeepSeek-Flash"}`), "fallback"); got != "DeepSeek-Flash" {
		t.Fatalf("got %q, want DeepSeek-Flash", got)
	}
	if got := requestedModel([]byte(`{}`), "MiniMax-M4"); got != "MiniMax-M4" {
		t.Fatalf("got %q, want MiniMax-M4", got)
	}
}
