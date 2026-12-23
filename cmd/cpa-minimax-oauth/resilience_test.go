package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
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

func TestStreamThreePhaseLimitsAndMaxResponseBytes(t *testing.T) {
	req := executorRequest{
		AuthID:   "a1",
		StreamID: "down-1",
		Model:    "MiniMax-M4",
		Payload:  []byte(`{"model":"MiniMax-M4","messages":[]}`),
	}
	st := storage{Region: "cn", AccessToken: "tok"}

	t.Run("open timeout cuts stalled stream open", func(t *testing.T) {
		oldClient, oldOpen, oldIdle, oldMax := httpClient, streamOpenTimeout, streamIdleTimeout, maxStreamDuration
		streamOpenTimeout = 40 * time.Millisecond
		streamIdleTimeout = time.Second
		maxStreamDuration = 5 * time.Second
		t.Cleanup(func() {
			httpClient, streamOpenTimeout, streamIdleTimeout, maxStreamDuration = oldClient, oldOpen, oldIdle, oldMax
		})

		httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		_, failure := sendMessages(context.Background(), req, st, make(chan http.Header, 1))
		if failure == nil || !strings.Contains(failure.Message, errStreamOpenTimeout.Error()) {
			t.Fatalf("expected open timeout cause, got %+v", failure)
		}
	})

	t.Run("idle timeout fires on silent upstream but ignores slow downstream emit", func(t *testing.T) {
		oldClient, oldRaw, oldOpen, oldIdle, oldMax := httpClient, rawHostCall, streamOpenTimeout, streamIdleTimeout, maxStreamDuration
		streamOpenTimeout = time.Second
		streamIdleTimeout = 70 * time.Millisecond
		maxStreamDuration = 5 * time.Second
		t.Cleanup(func() {
			httpClient, rawHostCall, streamOpenTimeout, streamIdleTimeout, maxStreamDuration = oldClient, oldRaw, oldOpen, oldIdle, oldMax
		})

		// 1) 上游静默超时。
		rawHostCall = func(string, []byte) ([]byte, error) { return mustHostOK(struct{}{}), nil }
		httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
			pr, pw := io.Pipe()
			go func() {
				defer pw.Close()
				_, _ = io.WriteString(pw, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"MiniMax-M4\"}}\n\n")
				<-r.Context().Done()
				_ = pw.CloseWithError(r.Context().Err())
			}()
			return &http.Response{StatusCode: 200, Body: pr}, nil
		})}
		_, failure := sendMessages(context.Background(), req, st, make(chan http.Header, 1))
		if failure == nil || !strings.Contains(failure.Message, errStreamIdleTimeout.Error()) {
			t.Fatalf("expected idle timeout cause, got %+v", failure)
		}

		// 2) 下游 emit 耗时超过 streamIdleTimeout，但上游本身按时吐数据，不应触发静默超时。
		var emitCount atomic.Int32
		rawHostCall = func(method string, _ []byte) ([]byte, error) {
			if method == methodHostStreamEmit {
				emitCount.Add(1)
				time.Sleep(110 * time.Millisecond)
			}
			return mustHostOK(struct{}{}), nil
		}
		httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
			pr, pw := io.Pipe()
			go func() {
				defer pw.Close()
				_, _ = io.WriteString(pw, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"MiniMax-M4\"}}\n\n")
				_, _ = io.WriteString(pw, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\"}\n\n")
				_, _ = io.WriteString(pw, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			}()
			return &http.Response{StatusCode: 200, Body: pr}, nil
		})}
		_, failure = sendMessages(context.Background(), req, st, make(chan http.Header, 1))
		if failure != nil || emitCount.Load() == 0 {
			t.Fatalf("slow downstream emit should not trigger upstream idle timeout: failure=%+v emits=%d", failure, emitCount.Load())
		}
	})

	t.Run("max stream duration cuts active stream", func(t *testing.T) {
		oldClient, oldRaw, oldOpen, oldIdle, oldMax := httpClient, rawHostCall, streamOpenTimeout, streamIdleTimeout, maxStreamDuration
		streamOpenTimeout = time.Second
		streamIdleTimeout = time.Second
		maxStreamDuration = 80 * time.Millisecond
		t.Cleanup(func() {
			httpClient, rawHostCall, streamOpenTimeout, streamIdleTimeout, maxStreamDuration = oldClient, oldRaw, oldOpen, oldIdle, oldMax
		})

		rawHostCall = func(string, []byte) ([]byte, error) { return mustHostOK(struct{}{}), nil }
		httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
			pr, pw := io.Pipe()
			go func() {
				defer pw.Close()
				_, _ = io.WriteString(pw, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"MiniMax-M4\"}}\n\n")
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-r.Context().Done():
						_ = pw.CloseWithError(r.Context().Err())
						return
					case <-ticker.C:
						if _, err := io.WriteString(pw, "data: {\"type\":\"ping\"}\n\n"); err != nil {
							return
						}
					}
				}
			}()
			return &http.Response{StatusCode: 200, Body: pr}, nil
		})}
		_, failure := sendMessages(context.Background(), req, st, make(chan http.Header, 1))
		if failure == nil || !strings.Contains(failure.Message, errMaxStreamDuration.Error()) {
			t.Fatalf("expected max stream duration cause, got %+v", failure)
		}
	})

	t.Run("max response bytes caps non-stream and stream", func(t *testing.T) {
		oldClient, oldMax := httpClient, maxResponseBytes
		maxResponseBytes = 128
		t.Cleanup(func() { httpClient, maxResponseBytes = oldClient, oldMax })

		httpClient = &http.Client{Transport: quotaTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"model":"MiniMax-M4","text":"` + strings.Repeat("a", 256) + `"}`))}, nil
		})}
		_, failure := sendMessages(context.Background(), req, st, nil)
		if failure == nil || !strings.Contains(failure.Message, "max response size") {
			t.Fatalf("expected non-stream size limit error, got %+v", failure)
		}

		var mu sync.Mutex
		var emitted int
		_, streamFailure := forwardLines(
			strings.NewReader("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"MiniMax-M4\"}}\n\ndata: "+strings.Repeat("b", 200)+"\n"),
			req, st, "MiniMax-M4",
			func([]byte) error {
				mu.Lock()
				emitted++
				mu.Unlock()
				return nil
			},
		)
		if streamFailure == nil || !strings.Contains(streamFailure.Message, "max response size") {
			t.Fatalf("expected stream size limit error, got %+v", streamFailure)
		}
	})
}

func mustHostOK(result any) []byte {
	raw, _ := okEnvelope(result)
	return raw
}

func TestStreamBeforeFirstEvent(t *testing.T) {
	oldClient, oldMax, oldIdle, oldRetry := httpClient, maxResponseBytes, streamIdleTimeout, transientRetryDelay
	t.Cleanup(func() {
		httpClient, maxResponseBytes, streamIdleTimeout, transientRetryDelay = oldClient, oldMax, oldIdle, oldRetry
	})
	maxResponseBytes, streamIdleTimeout, transientRetryDelay = 128, 20*time.Millisecond, 0
	for _, tc := range []struct {
		name, code string
		attempts   int
	}{
		{"oversize", "response_too_large", 1}, {"idle", "stream_limit", 1}, {"unavailable", "upstream_error", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			src := strings.NewReader(strings.Repeat("x", 1<<20))
			httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				switch tc.name {
				case "idle":
					pr, pw := io.Pipe()
					go func() { <-r.Context().Done(); _ = pw.CloseWithError(r.Context().Err()) }()
					return &http.Response{StatusCode: 200, Body: pr}, nil
				case "unavailable":
					return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
				default:
					return &http.Response{StatusCode: 200, Body: io.NopCloser(src)}, nil
				}
			})}
			req := executorRequest{Model: "MiniMax-M4", Payload: []byte(`{"model":"MiniMax-M4"}`)}
			headers := make(chan http.Header, 1)
			_, failure := sendMessages(context.Background(), req, storage{Region: "cn", AccessToken: "tok"}, headers)
			if calls != tc.attempts || failure == nil || failure.Code != tc.code || len(headers) != 0 {
				t.Errorf("calls=%d failure=%+v headers=%d", calls, failure, len(headers))
			}
			if read := src.Size() - int64(src.Len()); tc.name == "oversize" && read != maxResponseBytes+1 {
				t.Errorf("read %d bytes", read)
			}
		})
	}
}
