package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const countTokensTimeout = 3 * time.Second

// 直接调用上游 /v1/messages/count_tokens；任何异常或不可用都返回 0，不触发凭证冷却。
func handleExecutorCountTokens(request []byte) (any, error) {
	return handleExecutorCountTokensWithContext(context.Background(), request)
}

func handleExecutorCountTokensWithContext(parent context.Context, request []byte) (any, error) {
	var req executorRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, err
	}
	st, err := decodeStorage(req.StorageJSON)
	if err != nil || strings.TrimSpace(st.AccessToken) == "" {
		return countTokensResponse(0), nil
	}
	body, ok := buildCountTokensPayload(req.Payload, req.Model)
	if !ok {
		return countTokensResponse(0), nil
	}
	ctx, cancel := context.WithTimeout(context.WithValue(parent, callbackKey{}, req.HostCallbackID), countTokensTimeout)
	defer cancel()
	httpReq, err := newMavisLLMRequest(ctx, countTokensURL(st.Region), st.AccessToken, "application/json", body, req.Headers)
	if err != nil {
		return countTokensResponse(0), nil
	}
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return countTokensResponse(0), nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return countTokensResponse(0), nil
	}
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || out.InputTokens <= 0 {
		return countTokensResponse(0), nil
	}
	result := countTokensResponse(out.InputTokens)
	result.Headers = responseHeaders("application/json", resp.Header)
	return result, nil
}

func countTokensResponse(n int) executorResponse {
	payload, _ := json.Marshal(map[string]int{"input_tokens": max(0, n)})
	return executorResponse{Payload: payload, Headers: map[string][]string{"Content-Type": {"application/json"}}}
}

// 对齐 MiniMax Code CLI 的严格请求体：只保留输入相关字段，剥离生成参数，
// 并将字符串形式的 system 规范为 text 块数组，避免上游忽略。
func buildCountTokensPayload(raw []byte, fallbackModel string) ([]byte, bool) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil || len(in) == 0 {
		return nil, false
	}
	var model string
	if v, ok := in["model"]; ok {
		_ = json.Unmarshal(v, &model)
	}
	if model == "" {
		model = fallbackModel
	}
	messages, hasMessages := in["messages"]
	if model == "" || !hasMessages || len(bytes.TrimSpace(messages)) == 0 {
		return nil, false
	}
	out := map[string]any{
		"model":    model,
		"messages": messages,
		"stream":   false,
	}
	if sys := normalizeCountTokensSystem(in["system"]); sys != nil {
		out["system"] = sys
	}
	if tools := sanitizeCountTokensTools(in["tools"]); tools != nil {
		out["tools"] = tools
	}
	for _, key := range []string{"thinking", "tool_choice"} {
		if v := bytes.TrimSpace(in[key]); len(v) > 0 && !bytes.Equal(v, []byte("null")) {
			out[key] = json.RawMessage(v)
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func normalizeCountTokensSystem(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) != nil || text == "" {
			return nil
		}
		return []map[string]string{{"type": "text", "text": text}}
	}
	if trimmed[0] == '[' {
		return json.RawMessage(trimmed)
	}
	return nil
}

func sanitizeCountTokensTools(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var tools []map[string]json.RawMessage
	if json.Unmarshal(trimmed, &tools) != nil {
		return json.RawMessage(trimmed)
	}
	for _, tool := range tools {
		delete(tool, "eager_input_streaming")
	}
	return tools
}
