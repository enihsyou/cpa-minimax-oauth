package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRefreshContract(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	req, _ := json.Marshal(authRefreshRequest{AuthID: "file.json", StorageJSON: encodeStorage(storage{AccessToken: "old", RefreshToken: "first"})})
	for _, tc := range []struct {
		status                     int
		body, wantToken, wantError string
	}{
		{200, `{"access_token":"new","refresh_token":"second","expires_in":3600}`, "second", ""},
		{200, `{"access_token":"new","expires_in":3600}`, "first", ""},
		{401, `<html>401 Unauthorized private</html>`, "", "failed (http 401)"},
		{401, `{"error":"temporarily_unavailable","error_description":"status 401 private"}`, "", "failed (http 401)"},
		{400, `{"error":"invalid_grant","error_description":"private"}`, "", "status 400: invalid_grant"},
		{401, `{"error":"invalid_grant"}`, "", "status 401: invalid_grant"},
		{200, `{"access_token":"private","expires_in":"bad"}`, "", "failed (http 200)"},
	} {
		httpClient = &http.Client{Transport: quotaTransport(func(r *http.Request) (*http.Response, error) {
			if _, ok := r.Context().Deadline(); !ok || r.PostFormValue("refresh_token") != "first" {
				t.Fatal("missing deadline or wrong token")
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		result, err := handleAuthRefresh(context.Background(), req)
		if tc.wantError != "" {
			if err == nil || err.Error() != "minimax refresh "+tc.wantError {
				t.Fatalf("unexpected error: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out := result.(authRefreshResponse)
		st, err := decodeStorage(out.Auth.StorageJSON)
		if err != nil || st.AccessToken != "new" || st.RefreshToken != tc.wantToken || out.Auth.Metadata["refresh_token"] != tc.wantToken || out.Auth.Metadata["access_token"] != "new" || !out.NextRefreshAfter.Equal(time.Unix(st.ExpiresAt, 0).Add(-5*time.Minute)) || !out.NextRefreshAfter.After(time.Now()) {
			t.Fatal("inconsistent refresh data")
		}
	}
}
