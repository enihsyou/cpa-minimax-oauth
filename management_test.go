package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckinStatus(t *testing.T) {
	old := lastResults
	t.Cleanup(func() { lastResults = old })
	lastResults = []checkinResult{{Account: "private user", Detail: "private error", Status: "already", Points: 400}}
	data, _ := json.Marshal(checkinState())
	if strings.Contains(string(data), "private") || !strings.Contains(string(data), `"points":400`) || lastResults[0].Account == "" {
		t.Fatal("status exposed identity or modified original results")
	}
}
