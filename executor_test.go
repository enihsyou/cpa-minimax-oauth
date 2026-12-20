package main

import (
	"net/http"
	"strings"
	"testing"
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
		failure := forwardStream(strings.NewReader(tc.input), executorRequest{}, storage{}, "MiniMax-M4")
		if failure == nil || failure.Code != tc.code {
			t.Fatalf("unexpected stream failure: %+v", failure)
		}
	}
}

func TestStreamStartValidation(t *testing.T) {
	const start = "event: message_start\r\n: comment\r\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"M4\"}}\r\n\r\n"
	const end = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for _, want := range []string{"M4", "Other"} {
		var emitted strings.Builder
		failure := forwardLines(strings.NewReader(start+end), executorRequest{}, storage{}, want, func(line []byte) error {
			_, err := emitted.Write(line)
			return err
		})
		if want == "M4" {
			if failure != nil || emitted.String() != start+end {
				t.Fatalf("unexpected stream: %q, %+v", emitted.String(), failure)
			}
		} else if failure == nil || failure.HTTPStatus != 400 || emitted.Len() != 0 {
			t.Fatalf("model mismatch emitted %q, %+v", emitted.String(), failure)
		}
	}
}
