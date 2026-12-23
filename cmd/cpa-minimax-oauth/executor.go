package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const streamTimeout = 30 * time.Minute

var transientRetryDelay = 1500 * time.Millisecond

func retryableRejection(err *envelopeError) bool {
	if err == nil {
		return false
	}
	if err.Code == "transient_rate_limit" {
		return err.RetryAfterSeconds <= 5
	}
	return err.HTTPStatus == http.StatusBadGateway || err.HTTPStatus == http.StatusServiceUnavailable
}

// 异步 SSE 的生命周期超出插件 RPC。卸载前必须等最后一次 C 回调返回。
var streams struct {
	sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	active sync.WaitGroup
}

func startStreams() {
	streams.Lock()
	defer streams.Unlock()
	if streams.ctx == nil || streams.ctx.Err() != nil {
		streams.ctx, streams.cancel = context.WithCancel(context.Background())
	}
}

func stopStreams() {
	streams.Lock()
	defer streams.Unlock()
	if streams.cancel != nil {
		streams.cancel()
		streams.active.Wait()
	}
}

func execute(req executorRequest, stream bool) (any, *envelopeError) {
	st, err := decodeStorage(req.StorageJSON)
	if err != nil {
		return nil, &envelopeError{Code: "invalid_credential", Message: err.Error()}
	}
	if !stream {
		return sendMessages(context.Background(), req, st, nil)
	}
	if req.StreamID == "" {
		return nil, &envelopeError{Code: "request_scoped", HTTPStatus: 400, Message: "missing stream ID"}
	}
	streams.Lock()
	if streams.ctx == nil || streams.ctx.Err() != nil {
		streams.Unlock()
		return nil, &envelopeError{Code: "connection_lifecycle", Message: "plugin stopping"}
	}
	// CPA 只在打开流时接收响应头，等首条可转发数据确定最终重试结果。
	headers := make(chan http.Header, 1)
	ctx := streams.ctx
	streams.active.Go(func() {
		var failure *envelopeError
		defer func() {
			if r := recover(); r != nil {
				logRecoveredPanic(req.HostCallbackID, "executor.stream", r)
				failure = &envelopeError{Code: "plugin_panic", HTTPStatus: 500, Message: "minimax stream panic"}
			}
			close(headers)
			_, _ = hostCall(methodHostStreamClose, streamCloseRequest{StreamID: req.StreamID, ErrorDetail: failure})
		}()
		_, failure = sendMessages(ctx, req, st, headers)
	})
	streams.Unlock()
	return map[string]http.Header{"headers": <-headers}, nil
}

func responseHeaders(contentType string, upstream http.Header) http.Header {
	// CPA 负责逐跳字段和下游透传策略，凭证不进入响应头透传链路。
	h := make(http.Header, len(upstream)+1)
	for name, values := range upstream {
		key := http.CanonicalHeaderKey(name)
		switch key {
		case "Content-Type", "Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie",
			"X-Api-Key", "Api-Key", "X-Auth-Token", "X-Access-Token", "X-Refresh-Token":
			continue
		}
		h[key] = append(h[key], values...)
	}
	h.Set("Content-Type", contentType)
	return h
}

func sendMessages(parent context.Context, req executorRequest, st storage, headers chan<- http.Header) (any, *envelopeError) {
	timeout := requestTimeout()
	if headers != nil {
		timeout = streamTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	ctx = context.WithValue(ctx, callbackKey{}, req.HostCallbackID)
	ctx = context.WithValue(ctx, streamKey{}, headers != nil)
	if err := inference.acquire(ctx, req.AuthID); err != nil {
		return nil, transportError(err)
	}
	defer inference.release(req.AuthID)
	upstream := requestedModel(req.Payload, req.Model)
	for attempt := range 2 {
		res, failure, emitted := sendMessagesOnce(ctx, req, st, headers, upstream)
		if failure == nil || emitted || attempt == 1 || !retryableRejection(failure) {
			if failure != nil && failure.Code == "transient_transport" {
				reason := sanitizeLogValue(failure.Message, st)
				model := sanitizeLogValue(req.Model, st)
				hostLog(req.HostCallbackID, "warn", fmt.Sprintf("minimax transport failed model=%s stream=%v attempt=%d reason=%s", model, headers != nil, attempt+1, reason), map[string]any{
					"model":   model,
					"stream":  headers != nil,
					"attempt": attempt + 1,
					"reason":  reason,
				})
			}
			return res, failure
		}
		delay := max(transientRetryDelay, time.Duration(failure.RetryAfterSeconds)*time.Second)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, transportError(ctx.Err())
		case <-timer.C:
		}
	}
	return nil, nil
}

func sendMessagesOnce(ctx context.Context, req executorRequest, st storage, headers chan<- http.Header, upstream string) (any, *envelopeError, bool) {
	r, err := newMavisLLMRequest(ctx, messagesURL(st.Region), st.AccessToken, "text/event-stream, application/json, */*", req.Payload, req.Headers)
	if err != nil {
		return nil, transportError(err), false
	}
	resp, err := httpClient.Do(r)
	if err != nil {
		return nil, transportError(err), false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, rejection(req, st, resp.StatusCode, resp.Header, string(body)), false
	}
	if headers != nil {
		emitted, failure := forwardLines(resp.Body, req, st, upstream, func(line []byte) error {
			if headers != nil {
				headers <- responseHeaders("text/event-stream", resp.Header)
				headers = nil
			}
			_, err := hostCall(methodHostStreamEmit, streamEmitRequest{StreamID: req.StreamID, Payload: line})
			return err
		})
		return nil, failure, emitted
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, transportError(err), false
	}
	if got := echoedModel(body); got != "" && got != upstream {
		return nil, rejection(req, st, 400, nil, modelMismatch), false
	}
	return executorResponse{Payload: body, Headers: responseHeaders("application/json", resp.Header)}, nil, false
}

func transportError(err error) *envelopeError {
	code := "transient_transport"
	if errors.Is(err, context.Canceled) {
		code = "connection_lifecycle"
	}
	return &envelopeError{Code: code, HTTPStatus: 502, Message: err.Error()}
}

// CPA 的 Anthropic 转换器按行接收 data:，不能整帧发送。
func forwardLines(body io.Reader, req executorRequest, st storage, upstream string, emit func([]byte) error) (bool, *envelopeError) {
	reader := bufio.NewReaderSize(body, 64<<10)
	var pending [][]byte
	emitted := false
	complete := false
	errorEvent := false
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			blank := len(bytes.TrimSpace(line)) == 0
			if blank {
				errorEvent = false
			}
			// 在错误正文到达之前不能先发 event 行，否则宿主会提前提交 HTTP 200。
			if name, ok := bytes.CutPrefix(line, []byte("event:")); ok {
				kind := string(bytes.TrimSpace(name))
				errorEvent = kind == "error"
				// 首行就会让宿主提交 HTTP 200，先校验 message_start 的模型。
				if kind == "message_start" {
					pending = append(pending, line)
					continue
				}
				if errorEvent {
					continue
				}
			}
			if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				data = bytes.TrimSpace(data)
				var event struct {
					Type    string
					Model   string
					Message struct{ Model string }
				}
				_ = json.Unmarshal(data, &event)
				if errorEvent || event.Type == "error" {
					return emitted, rejection(req, st, 502, nil, string(data))
				}
				switch event.Type {
				case "message_stop":
					complete = true
				case "message_start":
					if got := firstNonEmpty(event.Message.Model, event.Model); got != "" && got != upstream {
						return emitted, rejection(req, st, 400, nil, modelMismatch)
					}
				}
				if bytes.Equal(data, []byte("[DONE]")) {
					complete = true
				}
			} else if len(pending) > 0 && !blank {
				pending = append(pending, line)
				continue
			}
			for _, held := range pending {
				emitted = true
				if err := emit(held); err != nil {
					return emitted, &envelopeError{Code: "connection_lifecycle", Message: err.Error()}
				}
			}
			pending = nil
			emitted = true
			if emitErr := emit(line); emitErr != nil {
				return emitted, &envelopeError{Code: "connection_lifecycle", Message: emitErr.Error()}
			}
		}
		if err != nil {
			if complete && err == io.EOF {
				return emitted, nil
			}
			reason := sanitizeErrorReason(err, st)
			model := sanitizeLogValue(req.Model, st)
			hostLog(req.HostCallbackID, "warn", fmt.Sprintf("minimax stream interrupted model=%s emitted=%v complete=%v reason=%s", model, emitted, complete, reason), map[string]any{
				"model":    model,
				"emitted":  emitted,
				"complete": complete,
				"reason":   reason,
			})
			return emitted, &envelopeError{Code: "stream_truncated", HTTPStatus: 502, Message: "MiniMax stream ended before completion"}
		}
	}
}

func sanitizeErrorReason(err error, st storage) string {
	if err == nil {
		return "unknown"
	}
	if errors.Is(err, io.EOF) {
		return "unexpected_eof"
	}
	return sanitizeLogValue(err.Error(), st)
}

func sanitizeLogValue(text string, st storage) string {
	for _, secret := range []string{st.AccessToken, st.RefreshToken} {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[REDACTED]")
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 200 {
		text = text[:200] + "..."
	}
	return text
}
