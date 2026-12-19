package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

func TestModelCatalogAndRouting(t *testing.T) {
	models := pluginModels()
	cases := []struct {
		id, name        string
		context, maxOut int64
	}{
		{"MiniMax-M4", "MiniMax-M4", 1000000, 262144},
		{"DeepSeek-V4.1-Flash-1217", "DeepSeek-Flash", 1000000, 393216},
		{"MiniMax-M3.1-Flash", "MiniMax-M3.1-Flash", 1000000, 512000},
		{"MiniMax-M3", "MiniMax-M3", 1000000, 512000},
		{"MiniMax-M2.7", "MiniMax-M2.7", 204800, 131072},
		{"MiniMax-M2.7-highspeed", "MiniMax-M2.7-highspeed", 204800, 131072},
	}
	if len(models) != len(cases) {
		t.Fatalf("got %d models, want %d", len(models), len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			i := slices.IndexFunc(models, func(m modelInfo) bool { return m.ID == tc.id })
			if i < 0 {
				t.Fatal("model missing from CPA catalog")
			}
			m := models[i]
			if m.Name != tc.name || m.ContextLength != tc.context || m.InputTokenLimit != tc.context || m.MaxCompletionTokens != tc.maxOut || m.OutputTokenLimit != tc.maxOut {
				t.Fatalf("unexpected model metadata: %+v", m)
			}
			payload := []byte(fmt.Sprintf(`{"model":%q,"output_config":{"effort":"high"}}`, tc.id))
			var req struct {
				Model        string
				OutputConfig struct{ Effort string } `json:"output_config"`
			}
			if err := json.Unmarshal(rewriteModel(payload, tc.id), &req); err != nil {
				t.Fatal(err)
			}
			if req.Model != tc.name || req.OutputConfig.Effort != "high" {
				t.Fatalf("unexpected upstream request: %+v", req)
			}
			body := []byte(fmt.Sprintf(`{"model":%q}`, tc.name))
			if got := string(restoreModelJSON(body, tc.id)); got != fmt.Sprintf(`{"model":%q}`, tc.id) {
				t.Errorf("unexpected response: %s", got)
			}
			frame := fmt.Sprintf("data: {\"message\":{\"model\":%q}}\n", tc.name)
			if got := string(restoreModelChunk([]byte(frame), tc.id)); got != fmt.Sprintf("data: {\"message\":{\"model\":%q}}\n", tc.id) {
				t.Errorf("unexpected SSE: %s", got)
			}
		})
	}
}
