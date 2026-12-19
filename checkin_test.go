package main

import (
	"encoding/json"
	"testing"
)

func TestAutoCheckinConfig(t *testing.T) {
	defer stopCheckinScheduler()
	for _, tc := range []struct {
		method, config string
		want           bool
	}{
		{methodPluginRegister, "region: cn", true},
		{methodPluginReconfigure, "auto-checkin: false", false},
		{methodPluginReconfigure, "auto-checkin: true", true},
		{methodPluginRegister, "auto-checkin: false", false},
		{methodPluginReconfigure, "", true},
	} {
		req, _ := json.Marshal(map[string][]byte{"config_yaml": []byte(tc.config)})
		if _, err := handleMethod(tc.method, req); err != nil {
			t.Fatal(err)
		}
		if got := checkinState()["auto_checkin"]; got != tc.want {
			t.Fatalf("%s %q: got %v, want %v", tc.method, tc.config, got, tc.want)
		}
	}
}

func TestCheckinLifecycle(t *testing.T) {
	defer stopCheckinScheduler()
	for _, method := range []string{"plugin.quiesce", "plugin.shutdown"} {
		startCheckinScheduler()
		done := schedulerDone
		startCheckinScheduler()
		if schedulerDone != done {
			t.Fatal("duplicate scheduler")
		}
		if _, err := handleMethod(method, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		default:
			t.Fatal("scheduler still running")
		}
	}
}
func TestCheckinComplete(t *testing.T) {
	ok := []checkinResult{{Status: "claimed"}, {Status: "already"}}
	if !checkinComplete(ok) || checkinComplete(nil) || checkinComplete(append(ok, checkinResult{Status: "error"})) {
		t.Fatal("partial failure should retry")
	}
}
