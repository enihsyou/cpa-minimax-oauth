package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

type callbackKey struct{}
type streamKey struct{}

// streamStartGrace 限制 host.http.do_stream 超时后同步等待迟到结果以就地关闭流的宽限窗口。
var streamStartGrace = 3 * time.Second

type hostTransport struct{}

type hostHTTPOperation struct {
	callbackID string
	id         string
	done       chan struct{}
	finishOnce sync.Once
	cancelOnce sync.Once
}

func (op *hostHTTPOperation) finish() {
	if op == nil {
		return
	}
	op.finishOnce.Do(func() { close(op.done) })
}

func (op *hostHTTPOperation) cancel() {
	if op == nil {
		return
	}
	op.cancelOnce.Do(func() {
		hostInFlight.Add(1)
		go func() {
			defer hostInFlight.Done()
			cancelHostHTTPNow(op.callbackID, op.id)
		}()
	})
	op.finish()
}

func cancelHostHTTPNow(callbackID, opID string) {
	if opID == "" {
		return
	}
	_, _ = hostCall("host.http.cancel", map[string]string{
		"operation_id":     opID,
		"host_callback_id": callbackID,
	})
}

func closeHostStreamNow(streamID string) {
	if streamID == "" {
		return
	}
	_, _ = hostCall("host.http.stream_close", map[string]string{"stream_id": streamID})
}

func decodeOperationID(raw []byte) string {
	result, err := decodeHostResult("host.http.operation_open", raw)
	if err != nil || len(result) == 0 {
		return ""
	}
	var op struct {
		ID string `json:"operation_id"`
	}
	if json.Unmarshal(result, &op) != nil {
		return ""
	}
	return op.ID
}

func decodeStreamID(raw []byte) string {
	result, err := decodeHostResult("host.http.do_stream", raw)
	if err != nil || len(result) == 0 {
		return ""
	}
	var out struct {
		StreamID string `json:"stream_id"`
	}
	if json.Unmarshal(result, &out) != nil {
		return ""
	}
	return out.StreamID
}

func openHostHTTP(ctx context.Context, callbackID string) (*hostHTTPOperation, error) {
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	payload, _ := json.Marshal(map[string]string{"host_callback_id": callbackID})
	// 若 operation_open 在取消后晚到返回，后台补发 cancel 避免宿主侧操作句柄泄漏。
	raw, _, err := hostCallBounded(ctx, "host.http.operation_open", payload, 0, func(lateRaw []byte) {
		if opID := decodeOperationID(lateRaw); opID != "" {
			cancelHostHTTPNow(callbackID, opID)
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, err
	}
	result, err := decodeHostResult("host.http.operation_open", raw)
	if err != nil {
		return nil, err
	}
	var opened struct {
		ID string `json:"operation_id"`
	}
	if err = json.Unmarshal(result, &opened); err != nil || opened.ID == "" {
		return nil, errors.New("CPA did not open HTTP operation")
	}
	op := &hostHTTPOperation{
		callbackID: callbackID,
		id:         opened.ID,
		done:       make(chan struct{}),
	}
	hostInFlight.Add(1)
	go func() {
		defer hostInFlight.Done()
		select {
		case <-ctx.Done():
			select {
			case <-op.done:
				return
			default:
			}
			op.cancel()
		case <-op.done:
		}
	}()
	return op, nil
}

// CPA owns proxy selection and request cancellation. The operation handle also
// lets local timeouts, stream limits and background check-ins cancel a blocking host call.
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
	op, err := openHostHTTP(ctx, id)
	if err != nil {
		return nil, err
	}
	streaming, _ := ctx.Value(streamKey{}).(bool)
	method := "host.http.do"
	if streaming {
		method = "host.http.do_stream"
	}
	payload, err := json.Marshal(map[string]any{
		"host_callback_id": id,
		"operation_id":     op.id,
		"url":              req.URL.String(),
		"method":           req.Method,
		"headers":          req.Header,
		"body":             body,
	})
	if err != nil {
		op.cancel()
		return nil, err
	}

	var raw []byte
	var late bool
	if streaming {
		// do_stream 超时后宿主可能仍完成建流：宽限期内同步关闭，更晚到达的由后台 abandon 关闭。
		raw, late, err = hostCallBounded(ctx, method, payload, streamStartGrace, func(lateRaw []byte) {
			if sid := decodeStreamID(lateRaw); sid != "" {
				closeHostStreamNow(sid)
			}
			op.cancel()
		})
		if late {
			if sid := decodeStreamID(raw); sid != "" {
				closeHostStreamNow(sid)
			}
			op.cancel()
			if cause := context.Cause(ctx); cause != nil {
				return nil, fmt.Errorf("host http do_stream timed out: %w", cause)
			}
			return nil, fmt.Errorf("host http do_stream timed out")
		}
	} else {
		raw, _, err = hostCallBounded(ctx, method, payload, 0, nil)
	}
	if err != nil {
		op.cancel()
		if cause := context.Cause(ctx); ctx.Err() != nil && cause != nil {
			return nil, cause
		}
		return nil, err
	}
	resultRaw, err := decodeHostResult(method, raw)
	if err != nil {
		op.cancel()
		return nil, err
	}
	var result struct {
		StatusCode   int
		StreamStatus int `json:"status_code"`
		Headers      http.Header
		Body         []byte
		StreamID     string `json:"stream_id"`
	}
	if err = json.Unmarshal(resultRaw, &result); err != nil {
		op.cancel()
		return nil, err
	}
	resp := &http.Response{StatusCode: result.StatusCode, Header: result.Headers, Request: req}
	if streaming {
		if result.StreamID == "" {
			op.cancel()
			return nil, errors.New("missing CPA HTTP stream")
		}
		resp.StatusCode = result.StreamStatus
		resp.Body = &hostBody{id: result.StreamID, op: op}
	} else {
		op.finish()
		resp.Body = io.NopCloser(bytes.NewReader(result.Body))
	}
	return resp, nil
}

type hostBody struct {
	id        string
	op        *hostHTTPOperation
	closeOnce sync.Once
	pending   []byte
	end       error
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
	var err error
	b.closeOnce.Do(func() {
		_, err = hostCall("host.http.stream_close", map[string]string{"stream_id": b.id})
		if err != nil {
			b.op.cancel()
		} else {
			b.op.finish()
		}
	})
	return err
}
