package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

type callbackKey struct{}
type streamKey struct{}

type hostTransport struct{}

// CPA owns proxy selection and request cancellation. The operation handle also
// lets local timeouts and background check-ins cancel a blocking host call.
func (hostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	var body []byte
	if req.Body != nil {
		defer req.Body.Close()
		var err error
		body, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
	}
	id, _ := ctx.Value(callbackKey{}).(string)
	raw, err := hostCall("host.http.operation_open", map[string]string{"host_callback_id": id})
	if err != nil {
		return nil, err
	}
	var op struct {
		ID string `json:"operation_id"`
	}
	if err = json.Unmarshal(raw, &op); err != nil || op.ID == "" {
		return nil, errors.New("CPA did not open HTTP operation")
	}
	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cancelled)
		_, _ = hostCall("host.http.cancel", map[string]string{"operation_id": op.ID, "host_callback_id": id})
	})
	finish := func() {
		if !stop() {
			<-cancelled
		}
	}
	method := "host.http.do"
	streaming, _ := ctx.Value(streamKey{}).(bool)
	if streaming {
		method = "host.http.do_stream"
	}
	raw, err = hostCall(method, map[string]any{"host_callback_id": id, "operation_id": op.ID, "url": req.URL.String(), "method": req.Method, "headers": req.Header, "body": body})
	if err != nil {
		finish()
		return nil, err
	}
	var result struct {
		StatusCode   int
		StreamStatus int `json:"status_code"`
		Headers      http.Header
		Body         []byte
		StreamID     string `json:"stream_id"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		finish()
		return nil, err
	}
	resp := &http.Response{StatusCode: result.StatusCode, Header: result.Headers, Request: req}
	if streaming {
		if result.StreamID == "" {
			finish()
			return nil, errors.New("missing CPA HTTP stream")
		}
		resp.StatusCode = result.StreamStatus
		resp.Body = &hostBody{id: result.StreamID, finish: finish}
	} else {
		finish()
		resp.Body = io.NopCloser(bytes.NewReader(result.Body))
	}
	return resp, nil
}

type hostBody struct {
	id      string
	finish  func()
	pending []byte
	end     error
}

func (b *hostBody) Read(p []byte) (int, error) {
	for len(b.pending) == 0 && b.end == nil {
		raw, err := hostCall("host.http.stream_read", map[string]string{"stream_id": b.id})
		if err != nil {
			return 0, err
		}
		var chunk struct {
			Payload []byte
			Error   string
			Done    bool
		}
		if err = json.Unmarshal(raw, &chunk); err != nil {
			return 0, err
		}
		b.pending = chunk.Payload
		if chunk.Error != "" {
			b.end = errors.New(redactText(chunk.Error))
		} else if chunk.Done {
			b.end = io.EOF
		}
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	if len(b.pending) == 0 {
		return n, b.end
	}
	return n, nil
}

func (b *hostBody) Close() error {
	b.finish()
	_, err := hostCall("host.http.stream_close", map[string]string{"stream_id": b.id})
	return err
}
