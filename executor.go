package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

const streamTimeout = 30 * time.Minute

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
		return sendMessages(context.Background(), req, st, false)
	}
	if req.StreamID == "" {
		return nil, &envelopeError{Code: "request_scoped", HTTPStatus: 400, Message: "missing stream ID"}
	}
	streams.Lock()
	defer streams.Unlock()
	if streams.ctx == nil || streams.ctx.Err() != nil {
		return nil, &envelopeError{Code: "connection_lifecycle", Message: "plugin stopping"}
	}
	streams.active.Go(func() {
		_, failure := sendMessages(streams.ctx, req, st, true)
		_, _ = hostCall(methodHostStreamClose, streamCloseRequest{StreamID: req.StreamID, ErrorDetail: failure})
	})
	return map[string]http.Header{"headers": {"Content-Type": {"text/event-stream"}}}, nil
}

func sendMessages(parent context.Context, req executorRequest, st storage, stream bool) (any, *envelopeError) {
	timeout := requestTimeout()
	if stream {
		timeout = streamTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	ctx = context.WithValue(ctx, callbackKey{}, req.HostCallbackID)
	ctx = context.WithValue(ctx, streamKey{}, stream)
	if err := inference.acquire(ctx, req.AuthID); err != nil {
		return nil, transportError(err)
	}
	defer inference.release(req.AuthID)
	upstream := upstreamForPayload(req.Payload, req.Model)
	r, err := newMessagesRequest(ctx, st.Region, st.AccessToken, rewriteModel(req.Payload, req.Model))
	if err != nil {
		return nil, transportError(err)
	}
	resp, err := httpClient.Do(r)
	if err != nil {
		return nil, transportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, rejection(req, st, resp.StatusCode, resp.Header, string(body))
	}
	if stream {
		return nil, forwardStream(resp.Body, req, st, upstream)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, transportError(err)
	}
	if got := echoedModel(body); got != "" && got != upstream {
		return nil, rejection(req, st, 400, nil, modelFallbackMessage(upstream, got))
	}
	return executorResponse{Payload: restoreModelJSON(body, req.Model), Headers: http.Header{"Content-Type": {"application/json"}}}, nil
}

func transportError(err error) *envelopeError {
	code := "transient_transport"
	if errors.Is(err, context.Canceled) {
		code = "connection_lifecycle"
	}
	return &envelopeError{Code: code, HTTPStatus: 502, Message: err.Error()}
}

// CPA 的 Anthropic 转换器按行接收 data:，不能整帧发送。
func forwardStream(body io.Reader, req executorRequest, st storage, upstream string) *envelopeError {
	reader := bufio.NewReaderSize(body, 64<<10)
	complete := false
	errorEvent := false
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			// 在错误正文到达之前不能先发 event 行，否则宿主会提前提交 HTTP 200。
			if name, ok := bytes.CutPrefix(line, []byte("event:")); ok {
				errorEvent = string(bytes.TrimSpace(name)) == "error"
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
					return rejection(req, st, 502, nil, string(data))
				}
				switch event.Type {
				case "message_stop":
					complete = true
				case "message_start":
					if got := firstNonEmpty(event.Message.Model, event.Model); got != "" && got != upstream {
						return rejection(req, st, 400, nil, modelFallbackMessage(upstream, got))
					}
				}
				if bytes.Equal(data, []byte("[DONE]")) {
					complete = true
				}
			}
			if _, emitErr := hostCall(methodHostStreamEmit, streamEmitRequest{StreamID: req.StreamID, Payload: restoreModelChunk(line, req.Model)}); emitErr != nil {
				return &envelopeError{Code: "connection_lifecycle", Message: emitErr.Error()}
			}
		}
		if err != nil {
			if complete && err == io.EOF {
				return nil
			}
			return &envelopeError{Code: "stream_truncated", HTTPStatus: 502, Message: "MiniMax stream ended before completion"}
		}
	}
}
