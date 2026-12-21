package main

import (
	"encoding/json"
	"testing"
)

func TestCountTokens(t *testing.T) {
	for _, tc := range []struct {
		payload string
		want    int
	}{
		{`{"messages":[{"content":"hello world"}]}`, 6},
		{`{"system":"hello","messages":[{"content":[{"type":"image"},{"type":"text","text":"hello"}]}]}`, 4810},
		{`{"messages":[{"content":[{"type":"thinking","thinking":"think"},{"type":"tool_use","name":"read","input":{}}]},{"content":[{"type":"tool_result","content":[{"type":"text","text":"ok"}]}]}]}`, 12},
		{`{"tools":[{"name":"read","description":"test","input_schema":{}}]}`, 9},
	} {
		req, _ := json.Marshal(executorRequest{Payload: []byte(tc.payload)})
		res, err := handleExecutorCountTokens(req)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]int
		if err := json.Unmarshal(res.(executorResponse).Payload, &got); err != nil || got["input_tokens"] != tc.want {
			t.Errorf("%s: %v", tc.payload, got)
		}
	}
}
