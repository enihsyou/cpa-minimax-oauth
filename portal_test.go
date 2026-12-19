package main

import (
	"encoding/json"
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
			Entries    []struct{ Identifier, Name string }
		}
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	r := resp.Result
	if r.Identifier != "minimax-code" || len(r.Entries) != 1 || r.Entries[0].Identifier != r.Identifier || r.Entries[0].Name != "MiniMax" {
		t.Fatalf("unexpected portal: %s", raw)
	}
}
