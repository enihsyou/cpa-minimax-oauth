package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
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

func TestHostCallbackBoundedTimeoutAndLateAbandon(t *testing.T) {
	t.Run("late operation_open cancels abandoned operation", func(t *testing.T) {
		oldRaw := rawHostCall
		t.Cleanup(func() { rawHostCall = oldRaw })

		releaseOpen := make(chan struct{})
		canceled := make(chan string, 1)
		rawHostCall = func(method string, payload []byte) ([]byte, error) {
			switch method {
			case "host.http.operation_open":
				<-releaseOpen
				return mustHostOK(map[string]string{"operation_id": "op-late"}), nil
			case "host.http.cancel":
				var req struct {
					OperationID string `json:"operation_id"`
				}
				_ = json.Unmarshal(payload, &req)
				canceled <- req.OperationID
				return mustHostOK(struct{}{}), nil
			default:
				return mustHostOK(struct{}{}), nil
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if _, err := openHostHTTP(ctx, "cb-1"); err == nil {
			t.Fatal("expected timeout from openHostHTTP")
		}
		close(releaseOpen)
		select {
		case id := <-canceled:
			if id != "op-late" {
				t.Fatalf("unexpected canceled op: %q", id)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("abandoned operation_open was not canceled")
		}
		hostInFlight.Wait()
	})

	t.Run("late do_stream closes abandoned stream", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			grace time.Duration
		}{
			{"within grace window", 500 * time.Millisecond},
			{"past grace window", 10 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				oldRaw, oldGrace := rawHostCall, streamStartGrace
				streamStartGrace = tc.grace
				t.Cleanup(func() {
					rawHostCall, streamStartGrace = oldRaw, oldGrace
				})

				var cancels atomic.Int32
				releaseStream := make(chan struct{})
				closedStream := make(chan string, 1)
				rawHostCall = func(method string, payload []byte) ([]byte, error) {
					switch method {
					case "host.http.operation_open":
						return mustHostOK(map[string]string{"operation_id": "op-s"}), nil
					case "host.http.cancel":
						cancels.Add(1)
						return mustHostOK(struct{}{}), nil
					case "host.http.do_stream":
						<-releaseStream
						return mustHostOK(map[string]any{"status_code": 200, "stream_id": "up-late"}), nil
					case "host.http.stream_close":
						var req struct {
							StreamID string `json:"stream_id"`
						}
						_ = json.Unmarshal(payload, &req)
						closedStream <- req.StreamID
						return mustHostOK(struct{}{}), nil
					default:
						return mustHostOK(struct{}{}), nil
					}
				}

				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
				defer cancel()
				ctx = context.WithValue(ctx, streamKey{}, true)
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.invalid/messages", strings.NewReader(`{}`))

				go func() {
					if tc.grace > 100*time.Millisecond {
						time.Sleep(50 * time.Millisecond)
					} else {
						time.Sleep(60 * time.Millisecond)
					}
					close(releaseStream)
				}()

				if _, err := (hostTransport{}).RoundTrip(req); err == nil {
					t.Fatal("expected timeout from RoundTrip")
				}
				select {
				case sid := <-closedStream:
					if sid != "up-late" {
						t.Fatalf("unexpected closed stream: %q", sid)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("late upstream stream was not closed")
				}
				hostInFlight.Wait()
				if cancels.Load() != 1 {
					t.Fatalf("cancel calls=%d", cancels.Load())
				}
			})
		}
	})

	t.Run("emit timeout unblocks caller while quiesce waits for orphan", func(t *testing.T) {
		oldRaw, oldEmit := rawHostCall, hostEmitTimeout
		hostEmitTimeout = 30 * time.Millisecond
		t.Cleanup(func() {
			rawHostCall, hostEmitTimeout = oldRaw, oldEmit
			lifecycle.activate()
		})
		lifecycle.activate()

		releaseEmit := make(chan struct{})
		rawHostCall = func(method string, _ []byte) ([]byte, error) {
			if method == methodHostStreamEmit {
				<-releaseEmit
			}
			return mustHostOK(struct{}{}), nil
		}

		err := emitStreamChunk("down-1", []byte("data: {}\n"))
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("expected emit timeout, got %v", err)
		}

		quiesceDone := make(chan struct{})
		go func() {
			quiescePlugin()
			close(quiesceDone)
		}()
		select {
		case <-quiesceDone:
			t.Fatal("quiesce returned before orphaned emit finished")
		case <-time.After(40 * time.Millisecond):
		}
		close(releaseEmit)
		select {
		case <-quiesceDone:
		case <-time.After(2 * time.Second):
			t.Fatal("quiesce did not complete after emit returned")
		}
	})
}

func mustHostOK(result any) []byte {
	raw, _ := okEnvelope(result)
	return raw
}
