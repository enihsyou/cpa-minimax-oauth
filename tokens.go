package main

import (
	"bytes"
	"encoding/json"
	"github.com/tiktoken-go/tokenizer"
	"sync"
)

var getTokenizer = sync.OnceValues(func() (tokenizer.Codec, error) { return tokenizer.Get(tokenizer.O200kBase) })

// MCode 0.8.8 的本地上下文预算。最终计费用上游返回的 usage。
func handleExecutorCountTokens(request []byte) (any, error) {
	var req executorRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, err
	}
	var body struct {
		System   json.RawMessage
		Messages []struct{ Content json.RawMessage }
		Tools    []struct {
			Name, Description string
			Schema            json.RawMessage `json:"input_schema"`
		}
	}
	if err := json.Unmarshal(req.Payload, &body); err != nil {
		return nil, err
	}
	codec, err := getTokenizer()
	if err != nil {
		return nil, err
	}
	count := func(text string) int {
		n, err := codec.Count(text)
		if err != nil {
			return len(text)
		}
		return n
	}
	total := 0
	if n := contentTokens(body.System, count); n > 0 {
		total += 4 + n
	}
	for _, msg := range body.Messages {
		total += 4 + contentTokens(msg.Content, count)
	}
	for _, tool := range body.Tools {
		total += 4 + count(tool.Name+"\n"+tool.Description+"\n"+compactJSON(tool.Schema))
	}
	payload, _ := json.Marshal(map[string]int{"input_tokens": max(1, total)})
	return executorResponse{Payload: payload, Headers: map[string][]string{"Content-Type": {"application/json"}}}, nil
}

func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	_ = json.Compact(&buf, raw)
	return buf.String()
}

func contentTokens(raw json.RawMessage, count func(string) int) int {
	if len(raw) == 0 {
		return 0
	}
	if raw[0] == '"' {
		var text string
		_ = json.Unmarshal(raw, &text)
		return count(text)
	}
	var blocks []struct {
		Type, Text, Thinking, Name string
		Input, Content             json.RawMessage
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return count(string(raw))
	}
	n := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			n += count(b.Text)
		case "thinking":
			n += count(b.Thinking)
		case "image", "video":
			n += 4800
		case "tool_use":
			n += count(b.Name) + count(compactJSON(b.Input))
		case "tool_result":
			n += contentTokens(b.Content, count)
		}
	}
	return n
}
