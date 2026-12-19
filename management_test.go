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

func TestManagementRouteScope(t *testing.T) {
	result, err := handleManagementRegister()
	if err != nil {
		t.Fatal(err)
	}
	reg := result.(managementRegistrationResponse)
	for _, route := range reg.Routes {
		if !strings.HasPrefix(route.Path, "/plugins/cpa-minimax-oauth/") {
			t.Fatalf("unscoped management route %s", route.Path)
		}
	}
}
