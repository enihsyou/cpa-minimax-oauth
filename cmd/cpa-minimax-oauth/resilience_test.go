package main

import (
	"errors"
	"strings"
	"testing"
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
