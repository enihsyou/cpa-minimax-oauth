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
	"sync"
	"time"
)

var (
	streamOpenTimeout         = 90 * time.Second
	streamIdleTimeout         = 5 * time.Minute
	maxStreamDuration         = time.Hour
	maxResponseBytes    int64 = 64 << 20
	transientRetryDelay       = 1500 * time.Millisecond
)

var (
	errStreamOpenTimeout = errors.New("stream did not open within request timeout")
	errStreamIdleTimeout = errors.New("stream exceeded stream idle timeout")
	errMaxStreamDuration = errors.New("stream exceeded max stream duration")
)

func retryableRejection(err *envelopeError) bool {
	if err == nil {
		return false
	}
	if err.Code == "transient_rate_limit" {
		return err.RetryAfterSeconds <= 5
	}
	if err.Code != "upstream_error" && err.Code != "transient_transport" && err.Code != "stream_truncated" {
		return false
	}
	return err.HTTPStatus == http.StatusBadGateway || err.HTTPStatus == http.StatusServiceUnavailable
}

func startStreams() {
	lifecycle.activate()
}

func stopStreams() {
	quiescePlugin()
}

func execute(req executorRequest, stream bool) (any, *envelopeError) {
	return executeWithContext(context.Background(), req, stream)
}

func executeWithContext(ctx context.Context, req executorRequest, stream bool) (any, *envelopeError) {
	st, err := decodeStorage(req.StorageJSON)
	if err != nil {
		return nil, &envelopeError{Code: "invalid_credential", Message: redactText(err.Error())}
	}
	if !stream {
		return sendMessages(ctx, req, st, nil)
	}
	if req.StreamID == "" {
		return nil, &envelopeError{Code: "request_scoped", HTTPStatus: 400, Message: "missing stream ID"}
	}
	// CPA 只在打开流时接收响应头，等首条可转发数据确定最终重试结果。
	headers := make(chan http.Header, 1)
	spawned := lifecycle.spawn(func(workCtx context.Context) {
		var failure *envelopeError
		defer func() {
			if r := recover(); r != nil {
				logRecoveredPanic(req.HostCallbackID, "executor.stream", r)
				failure = &envelopeError{Code: "plugin_panic", HTTPStatus: 500, Message: "minimax stream panic"}
			}
			close(headers)
			closeDownstreamStream(req.StreamID, failure, st)
		}()
		_, failure = sendMessages(workCtx, req, st, headers)
	})
	if !spawned {
		return nil, &envelopeError{Code: "plugin_quiescing", HTTPStatus: 503, Message: "plugin is stopping"}
	}
	return map[string]http.Header{"headers": <-headers}, nil
}

func emitStreamChunk(streamID string, payload []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), hostEmitTimeout)
	defer cancel()
	_, err := hostCallContext(ctx, methodHostStreamEmit, streamEmitRequest{StreamID: streamID, Payload: payload})
	return err
}

func closeDownstreamStream(streamID string, failure *envelopeError, st storage) {
	var detail *envelopeError
	if failure != nil {
		copied := *failure
		copied.Message = redactText(copied.Message, st.AccessToken, st.RefreshToken)
		detail = &copied
	}
	ctx, cancel := context.WithTimeout(context.Background(), hostEmitTimeout)
	defer cancel()
	_, _ = hostCallContext(ctx, methodHostStreamClose, streamCloseRequest{StreamID: streamID, ErrorDetail: detail})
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

type streamPhase int

const (
	streamOpening streamPhase = iota
	streamOpen
	streamStopped
)

// streamLimits 把单条流拆成打开超时与 chunk 间静默超时；下游发射耗时不计入上游静默。
type streamLimits struct {
	cancel  context.CancelCauseFunc
	idleFor time.Duration

	mu       sync.Mutex
	phase    streamPhase
	open     *time.Timer
	idle     *time.Timer
	reading  bool
	received bool
	deadline time.Time
}

func startStreamLimits(cancel context.CancelCauseFunc, openTimeout, idleTimeout time.Duration) *streamLimits {
	l := &streamLimits{cancel: cancel, idleFor: idleTimeout}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open = time.AfterFunc(openTimeout, l.openExpired)
	return l
}

func (l *streamLimits) openExpired() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase == streamOpening {
		l.cancel(errStreamOpenTimeout)
	}
}

func (l *streamLimits) opened() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase != streamOpening {
		return
	}
	l.phase = streamOpen
	l.open.Stop()
	l.deadline = time.Now().Add(l.idleFor)
	l.idle = time.AfterFunc(l.idleFor, l.idleExpired)
}

func (l *streamLimits) readStarted() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase != streamOpen {
		return
	}
	l.reading = true
	if l.received {
		l.received = false
		l.deadline = time.Now().Add(l.idleFor)
	}
	l.idle.Reset(time.Until(l.deadline))
}

func (l *streamLimits) readDone(gotData bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reading = false
	l.received = l.received || gotData
}

func (l *streamLimits) idleExpired() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.phase != streamOpen || !l.reading {
		return
	}
	if wait := time.Until(l.deadline); wait > 0 {
		l.idle.Reset(wait)
		return
	}
	l.cancel(errStreamIdleTimeout)
}

func (l *streamLimits) stop() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.phase = streamStopped
	l.open.Stop()
	if l.idle != nil {
		l.idle.Stop()
	}
}

type idleTrackedReader struct {
	r      io.Reader
	limits *streamLimits
}

func (r *idleTrackedReader) Read(p []byte) (int, error) {
	r.limits.readStarted()
	n, err := r.r.Read(p)
	r.limits.readDone(n > 0)
	return n, err
}

func streamLimitCause(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	cause := context.Cause(ctx)
	for _, limit := range []error{errStreamOpenTimeout, errStreamIdleTimeout, errMaxStreamDuration} {
		if errors.Is(cause, limit) {
			return limit
		}
	}
	return nil
}

func sendMessages(parent context.Context, req executorRequest, st storage, headers chan<- http.Header) (any, *envelopeError) {
	var (
		ctx    context.Context
		cancel func()
	)
	if headers != nil {
		streamCtx, cancelCause := context.WithCancelCause(parent)
		ceiling := time.AfterFunc(maxStreamDuration, func() { cancelCause(errMaxStreamDuration) })
		ctx = streamCtx
		cancel = func() {
			ceiling.Stop()
			cancelCause(nil)
		}
	} else {
		timeoutCtx, cancelTimeout := context.WithTimeout(parent, requestTimeout())
		ctx = timeoutCtx
		cancel = cancelTimeout
	}
	defer cancel()
	ctx = context.WithValue(ctx, callbackKey{}, req.HostCallbackID)
	ctx = context.WithValue(ctx, streamKey{}, headers != nil)
	if err := inference.acquire(ctx, req.AuthID); err != nil {
		if limit := streamLimitCause(ctx); limit != nil {
			err = limit
		}
		return nil, transportError(err, st)
	}
	defer inference.release(req.AuthID)
	upstream := requestedModel(req.Payload, req.Model)
	for attempt := range 2 {
		res, failure, emitted := sendMessagesOnce(ctx, req, st, headers, upstream)
		if failure == nil || emitted || attempt == 1 || !retryableRejection(failure) {
			if failure != nil && (failure.Code == "transient_transport" || failure.Code == "stream_limit") {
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
			err := ctx.Err()
			if limit := streamLimitCause(ctx); limit != nil {
				err = limit
			}
			return nil, transportError(err, st)
		case <-timer.C:
		}
	}
	return nil, nil
}

func sendMessagesOnce(ctx context.Context, req executorRequest, st storage, headers chan<- http.Header, upstream string) (any, *envelopeError, bool) {
	reqCtx := ctx
	var limits *streamLimits
	if headers != nil {
		attemptCtx, cancelAttempt := context.WithCancelCause(ctx)
		limits = startStreamLimits(cancelAttempt, streamOpenTimeout, streamIdleTimeout)
		defer func() {
			limits.stop()
			cancelAttempt(nil)
		}()
		reqCtx = attemptCtx
	}

	r, err := newMavisLLMRequest(reqCtx, messagesURL(st.Region), st.AccessToken, "text/event-stream, application/json, */*", req.Payload, req.Headers)
	if err != nil {
		return nil, transportError(err, st), false
	}
	resp, err := httpClient.Do(r)
	if err != nil {
		if limit := streamLimitCause(reqCtx); limit != nil {
			err = limit
		}
		return nil, transportError(err, st), false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if reqCtx.Err() != nil {
			return nil, transportError(context.Cause(reqCtx), st), false
		}
		return nil, rejection(req, st, resp.StatusCode, resp.Header, string(body)), false
	}
	if headers != nil {
		limits.opened()
		body := io.Reader(&idleTrackedReader{r: resp.Body, limits: limits})
		emitted, failure := forwardLinesWithContext(reqCtx, body, req, st, upstream, func(line []byte) error {
			if headers != nil {
				headers <- responseHeaders("text/event-stream", resp.Header)
				headers = nil
			}
			return emitStreamChunk(req.StreamID, line)
		})
		return nil, failure, emitted
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, transportError(err, st), false
	}
	if int64(len(body)) > maxResponseBytes {
		return nil, &envelopeError{Code: "response_too_large", HTTPStatus: 502, Message: "MiniMax response exceeded max response size"}, false
	}
	if got := echoedModel(body); got != "" && got != upstream {
		return nil, rejection(req, st, 400, nil, modelMismatch), false
	}
	return executorResponse{Payload: body, Headers: responseHeaders("application/json", resp.Header)}, nil, false
}

func transportError(err error, st storage) *envelopeError {
	code := "transient_transport"
	switch {
	case streamLimitCauseErr(err) != nil:
		code = "stream_limit"
	case errors.Is(err, context.Canceled):
		code = "connection_lifecycle"
	}
	return &envelopeError{Code: code, HTTPStatus: 502, Message: redactText(err.Error(), st.AccessToken, st.RefreshToken)}
}

func streamLimitCauseErr(err error) error {
	for _, limit := range []error{errStreamOpenTimeout, errStreamIdleTimeout, errMaxStreamDuration} {
		if errors.Is(err, limit) {
			return limit
		}
	}
	return nil
}

// CPA 的 Anthropic 转换器按行接收 data:，不能整帧发送。
func forwardLines(body io.Reader, req executorRequest, st storage, upstream string, emit func([]byte) error) (bool, *envelopeError) {
	return forwardLinesWithContext(context.Background(), body, req, st, upstream, emit)
}

func forwardLinesWithContext(ctx context.Context, body io.Reader, req executorRequest, st storage, upstream string, emit func([]byte) error) (bool, *envelopeError) {
	// 先限制读取量，避免 ReadBytes 为没有换行的响应持续分配内存。
	reader := bufio.NewReaderSize(io.LimitReader(body, maxResponseBytes+1), 64<<10)
	var pending [][]byte
	var totalBytes int64
	emitted := false
	complete := false
	errorEvent := false
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			totalBytes += int64(len(line))
			if totalBytes > maxResponseBytes {
				model := sanitizeLogValue(req.Model, st)
				hostLog(req.HostCallbackID, "warn", fmt.Sprintf("minimax stream interrupted model=%s emitted=%v complete=%v reason=max_response_bytes", model, emitted, complete), map[string]any{
					"model":    model,
					"emitted":  emitted,
					"complete": complete,
					"reason":   "max_response_bytes",
				})
				return emitted, &envelopeError{Code: "response_too_large", HTTPStatus: 502, Message: "MiniMax stream exceeded max response size"}
			}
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
					return emitted, &envelopeError{Code: "connection_lifecycle", Message: redactText(err.Error(), st.AccessToken, st.RefreshToken)}
				}
			}
			pending = nil
			emitted = true
			if emitErr := emit(line); emitErr != nil {
				return emitted, &envelopeError{Code: "connection_lifecycle", Message: redactText(emitErr.Error(), st.AccessToken, st.RefreshToken)}
			}
		}
		if err != nil {
			if complete && err == io.EOF {
				return emitted, nil
			}
			if ctx.Err() != nil {
				return emitted, transportError(context.Cause(ctx), st)
			}
			reason := sanitizeErrorReason(err, st)
			model := sanitizeLogValue(req.Model, st)
			hostLog(req.HostCallbackID, "warn", fmt.Sprintf("minimax stream interrupted model=%s emitted=%v complete=%v reason=%s", model, emitted, complete, reason), map[string]any{
				"model":    model,
				"emitted":  emitted,
				"complete": complete,
				"reason":   reason,
			})
			msg := "MiniMax stream ended before completion"
			return emitted, &envelopeError{Code: "stream_truncated", HTTPStatus: 502, Message: msg}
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
	return redactLogValue(text, st.AccessToken, st.RefreshToken)
}
