package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRejection(t *testing.T) {
	st := storage{AccessToken: "private-access", RefreshToken: "private-refresh"}
	for _, tc := range []struct {
		status     int
		body, code string
	}{
		{400, "bad request", "request_scoped"},
		{401, `{"message":"private-access private-refresh"}`, "upstream_error"},
		{429, `{"base_resp":{"status_code":2053}}`, "model_quota"},
		{429, "slow down", "transient_rate_limit"},
	} {
		detail := rejection(executorRequest{}, st, tc.status, http.Header{"Retry-After": {"37"}}, tc.body)
		if detail.HTTPStatus != tc.status || detail.Code != tc.code || detail.RetryAfterSeconds != 37 || strings.Contains(detail.Message, "private-") {
			t.Errorf("%+v", detail)
		}
	}
}
func TestStreamFailure(t *testing.T) {
	for _, tc := range []struct{ input, code string }{
		{"", "stream_truncated"},
		{"event: error\r\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\"}}\n", "transient_rate_limit"},
	} {
		emitted, failure := forwardLines(strings.NewReader(tc.input), executorRequest{}, storage{}, "MiniMax-M4", nil)
		if emitted || failure == nil || failure.Code != tc.code {
			t.Fatalf("unexpected stream failure: emitted=%v failure=%+v", emitted, failure)
		}
	}
}

func TestStreamStartValidation(t *testing.T) {
	const start = "event: message_start\r\n: comment\r\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"M4\"}}\r\n\r\n"
	const end = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for _, want := range []string{"M4", "Other"} {
		var emitted strings.Builder
		sent, failure := forwardLines(strings.NewReader(start+end), executorRequest{}, storage{}, want, func(line []byte) error {
			_, err := emitted.Write(line)
			return err
		})
		if want == "M4" {
			if !sent || failure != nil || emitted.String() != start+end {
				t.Fatalf("unexpected stream: sent=%v %q, %+v", sent, emitted.String(), failure)
			}
		} else if sent || failure == nil || failure.HTTPStatus != 400 || emitted.Len() != 0 {
			t.Fatalf("model mismatch emitted sent=%v %q, %+v", sent, emitted.String(), failure)
		}
	}
}

func TestSendMessagesTransientRetry(t *testing.T) {
	oldClient, oldDelay := httpClient, transientRetryDelay
	transientRetryDelay = time.Millisecond
	t.Cleanup(func() { httpClient, transientRetryDelay = oldClient, oldDelay })

	req := executorRequest{
		AuthID:  "a1",
		Model:   "MiniMax-M4",
		Payload: []byte(`{"model":"MiniMax-M4","messages":[{"role":"user","content":"hi"}]}`),
	}
	st := storage{Region: "cn", AccessToken: "tok"}
	okResp := func() *http.Response {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"model":"MiniMax-M4","id":"msg_1"}`))}
	}

	for _, tc := range []struct {
		name      string
		firstCode int
		firstHdr  http.Header
		firstBody string
		wantCalls int
		wantOK    bool
	}{
		{"503 retries once and succeeds", 503, nil, `{"error":{"type":"overloaded_error"}}`, 2, true},
		{"502 retries once and succeeds", 502, nil, `bad gateway`, 2, true},
		{"429 transient retries once", 429, http.Header{"Retry-After": {"0"}}, `{"error":{"type":"rate_limit_error"}}`, 2, true},
		{"429 long retry-after skips retry", 429, http.Header{"Retry-After": {"40"}}, `{"error":{"type":"rate_limit_error"}}`, 1, false},
		{"429 model_quota skips retry", 429, nil, `{"base_resp":{"status_code":2053}}`, 1, false},
		{"400 skips retry", 400, nil, `{"error":{"type":"invalid_request_error"}}`, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			httpClient = &http.Client{Transport: quotaTransport(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return &http.Response{StatusCode: tc.firstCode, Header: tc.firstHdr, Body: io.NopCloser(strings.NewReader(tc.firstBody))}, nil
				}
				return okResp(), nil
			})}
			res, failure := sendMessages(context.Background(), req, st, nil)
			if calls != tc.wantCalls {
				t.Fatalf("calls=%d want %d", calls, tc.wantCalls)
			}
			if tc.wantOK && (failure != nil || res == nil) {
				t.Fatalf("expected success, got res=%v failure=%+v", res, failure)
			}
			if !tc.wantOK && failure == nil {
				t.Fatalf("expected failure, got %+v", res)
			}
		})
	}

	t.Run("streaming pre-emit error retries once", func(t *testing.T) {
		calls := 0
		httpClient = &http.Client{Transport: quotaTransport(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: 200, Header: http.Header{"X-Session-Id": {"failed"}}, Body: io.NopCloser(strings.NewReader("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\"}}\n\n"))}, nil
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"X-Session-Id": {"success"}}, Body: io.NopCloser(strings.NewReader("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"MiniMax-M4\"}}\n\n"))}, nil
		})}
		headers := make(chan http.Header, 2)
		_, failure := sendMessages(context.Background(), req, st, headers)
		if len(headers) != 1 || (<-headers).Get("X-Session-Id") != "success" {
			t.Fatal("expected only the successful attempt's session ID")
		}
		// Second attempt emits via hostCall (unavailable in unit test -> connection_lifecycle), proving retry occurred.
		if calls != 2 || failure == nil || failure.Code != "connection_lifecycle" {
			t.Fatalf("expected 2 attempts with post-retry emit, got calls=%d failure=%+v", calls, failure)
		}
	})

	t.Run("streaming post-emit error does not retry", func(t *testing.T) {
		calls := 0
		httpClient = &http.Client{Transport: quotaTransport(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"MiniMax-M4\"}}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\"}}\n\n"))}, nil
		})}
		_, failure := sendMessages(context.Background(), req, st, make(chan http.Header, 1))
		if calls != 1 || failure == nil {
			t.Fatalf("post-emit error must not retry: calls=%d failure=%+v", calls, failure)
		}
	})
}

func TestRejectionPrivacy(t *testing.T) {
	st := storage{AccessToken: "private-access", RefreshToken: "private-refresh"}
	private := "private-account private-prompt private-access private-refresh " + strings.Repeat("x", 5000)
	for _, body := range []string{
		private,
		`{"message":"` + private + `","error":{"type":"private-account","message":"` + private + `"},"base_resp":{"status_code":2053,"status_msg":"` + private + `"}}`,
	} {
		detail, fields := rejectionDetails("M4", st, 429, http.Header{"Retry-After": {"12"}}, body)
		logged, err := json.Marshal(fields)
		if err != nil || strings.Contains(string(logged)+detail.Message, "private") || len(detail.Message) > 256 || len(logged) > 256 {
			t.Fatalf("unsafe diagnostics: %v", err)
		}
		if len(fields) != 5 || fields["status"] != 429 || fields["model"] != "M4" || fields["retry_after_seconds"] != 12 || fields["error_type"] != "rate_limit_error" {
			t.Fatalf("missing diagnostics: %v", fields)
		}
		if strings.HasPrefix(body, "{") && (fields["business_code"] != 2053 || !strings.Contains(detail.Message, "2053")) {
			t.Fatal("missing business code")
		}
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestStreamInterruptLogsSanitizedReason(t *testing.T) {
	oldLog := hostLog
	t.Cleanup(func() { hostLog = oldLog })

	var mu sync.Mutex
	var gotLevel, gotMsg string
	var gotFields map[string]any
	hostLog = func(_ string, level, msg string, fields map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		gotLevel, gotMsg, gotFields = level, msg, fields
	}

	st := storage{AccessToken: "secret-access-token"}
	emitted, failure := forwardLines(failingReader{err: errors.New("reset by peer secret-access-token")}, executorRequest{Model: "MiniMax-M4"}, st, "MiniMax-M4", nil)
	if emitted || failure == nil || failure.Code != "stream_truncated" {
		t.Fatalf("unexpected result: emitted=%v failure=%+v", emitted, failure)
	}
	if gotLevel != "warn" || !strings.Contains(gotMsg, "reset by peer") || strings.Contains(gotMsg, "secret-access-token") {
		t.Fatalf("unexpected stream log: level=%s msg=%q fields=%+v", gotLevel, gotMsg, gotFields)
	}
}

func TestStreamPanicRecoveryUnblocksHeaders(t *testing.T) {
	oldClient, oldLog := httpClient, hostLog
	t.Cleanup(func() {
		httpClient, hostLog = oldClient, oldLog
		stopStreams()
		lifecycle.activate()
	})

	logged := make(chan string, 1)
	hostLog = func(_ string, level, msg string, _ map[string]any) {
		if level == "error" {
			select {
			case logged <- msg:
			default:
			}
		}
	}
	httpClient = &http.Client{Transport: quotaTransport(func(*http.Request) (*http.Response, error) {
		panic("private request body")
	})}
	startStreams()
	req := executorRequest{
		AuthID:      "a1",
		StreamID:    "s1",
		Model:       "MiniMax-M4",
		StorageJSON: encodeStorage(storage{AccessToken: "tok"}),
		Payload:     []byte(`{"model":"MiniMax-M4"}`),
	}
	res, failure := execute(req, true)
	if failure != nil || res == nil {
		t.Fatalf("execute should not deadlock or fail synchronously: res=%v failure=%+v", res, failure)
	}
	stopStreams()
	select {
	case msg := <-logged:
		if !strings.Contains(msg, "executor.stream") || !strings.Contains(msg, "panic_type=string") || strings.Contains(msg, "private request body") {
			t.Fatalf("unexpected panic log: %q", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("expected panic recovery log")
	}
}
