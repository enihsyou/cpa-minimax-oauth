package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRedactTextAndEnvelopes(t *testing.T) {
	raw := `Get "https://api.example/v1?access_token=tok_q1&keep=yes&api_key=ak_99": Authorization: Bearer eyJhbGciOi.secret, x-api-key: sk-raw-123, custom=my_refresh`
	got := redactText(raw, "my_refresh")
	for _, leaked := range []string{"tok_q1", "ak_99", "eyJhbGciOi.secret", "sk-raw-123", "my_refresh"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("leaked %q in %q", leaked, got)
		}
	}
	if !strings.Contains(got, "keep=yes") {
		t.Fatalf("non-secret param stripped: %q", got)
	}
	if second := redactText(got, "my_refresh"); second != got {
		t.Fatalf("redactText is not idempotent:\nfirst:  %q\nsecond: %q", got, second)
	}

	envBytes := errorEnvelopeWithStatus("upstream_error", "failed with Bearer abc.def and ?token=xyz", 502)
	if strings.Contains(string(envBytes), "abc.def") || strings.Contains(string(envBytes), "xyz") {
		t.Fatalf("errorEnvelope leaked secret: %s", string(envBytes))
	}

	te := transportError(errors.New("dial failed: https://x?token=sec1 Bearer sec2 my_tok"), storage{AccessToken: "my_tok"})
	for _, leaked := range []string{"sec1", "sec2", "my_tok"} {
		if strings.Contains(te.Message, leaked) {
			t.Fatalf("transportError leaked %q: %q", leaked, te.Message)
		}
	}
}

func TestQuiesceRejectsNewCallsAndDrainsInFlightNonStream(t *testing.T) {
	oldRaw := rawHostCall
	t.Cleanup(func() {
		rawHostCall = oldRaw
		lifecycle.activate()
	})
	lifecycle.activate()

	inDo := make(chan struct{})
	cancelSeen := make(chan string, 1)
	releaseDo := make(chan struct{})

	rawHostCall = func(method string, payload []byte) ([]byte, error) {
		switch method {
		case "host.http.operation_open":
			return mustHostOK(map[string]string{"operation_id": "op-1"}), nil
		case "host.http.do":
			close(inDo)
			<-releaseDo
			return nil, errors.New("canceled by host")
		case "host.http.cancel":
			var req struct {
				OperationID string `json:"operation_id"`
			}
			_ = json.Unmarshal(payload, &req)
			select {
			case cancelSeen <- req.OperationID:
			default:
			}
			return mustHostOK(struct{}{}), nil
		default:
			return mustHostOK(struct{}{}), nil
		}
	}

	execPayload, _ := json.Marshal(executorRequest{
		AuthID:      "a1",
		Model:       "MiniMax-M4",
		StorageJSON: encodeStorage(storage{AccessToken: "tok"}),
		Payload:     []byte(`{"model":"MiniMax-M4","messages":[]}`),
	})
	execDone := make(chan []byte, 1)
	go func() {
		raw, _ := handleMethod(methodExecutorExecute, execPayload)
		execDone <- raw
	}()

	select {
	case <-inDo:
	case <-time.After(2 * time.Second):
		t.Fatal("non-stream request never reached host.http.do")
	}

	quiesceDone := make(chan struct{})
	go func() {
		_, _ = handleMethod("plugin.quiesce", nil)
		close(quiesceDone)
	}()

	// Quiesce 必须触发 host.http.cancel。
	select {
	case opID := <-cancelSeen:
		if opID != "op-1" {
			t.Fatalf("unexpected canceled op: %q", opID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("quiesce did not trigger host.http.cancel")
	}

	// 新调用在 quiesce 后必须立刻被拒绝。
	raw, err := handleMethod(methodModelStatic, nil)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	_ = json.Unmarshal(raw, &env)
	if env.OK || env.Error == nil || env.Error.Code != "plugin_quiescing" {
		t.Fatalf("expected plugin_quiescing, got %s", string(raw))
	}

	// 在 host.http.do 还没真正返回前，quiesce 绝对不能提前结束。
	select {
	case <-quiesceDone:
		t.Fatal("quiesce returned while host callback was still in flight")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseDo)
	select {
	case <-quiesceDone:
	case <-time.After(2 * time.Second):
		t.Fatal("quiesce did not finish after host callback exited")
	}
	<-execDone
}

func mustHostOK(result any) []byte {
	raw, _ := okEnvelope(result)
	return raw
}
