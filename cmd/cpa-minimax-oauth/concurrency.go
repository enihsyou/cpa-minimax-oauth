package main

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// 同一凭证的流式和非流式请求共享名额。热更新只影响之后的准入，不中断已有请求。
type requestSlots struct {
	mu      sync.Mutex
	limit   int
	active  map[string]int
	changed chan struct{}
}

const defaultMaxConcurrency = 0

var inference = requestSlots{limit: defaultMaxConcurrency, active: make(map[string]int), changed: make(chan struct{})}

func (s *requestSlots) setLimit(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit = n
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *requestSlots) acquire(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.limit > 0 && s.active[id] >= s.limit {
		changed := s.changed
		s.mu.Unlock()
		// 排队期间尚未发起宿主 HTTP 操作，需要单独观察客户端断开。
		var poll <-chan time.Time
		callback, _ := ctx.Value(callbackKey{}).(string)
		if callback != "" {
			poll = time.After(500 * time.Millisecond)
		}
		select {
		case <-poll:
			pollCtx, cancel := context.WithTimeout(ctx, hostEmitTimeout)
			raw, err := hostCallContext(pollCtx, "host.context.done", map[string]string{"host_callback_id": callback})
			cancel()
			var state struct{ Done bool }
			if err != nil || json.Unmarshal(raw, &state) != nil || state.Done {
				s.mu.Lock()
				return context.Canceled
			}
		case <-changed:
		case <-ctx.Done():
		}
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	s.active[id]++
	return nil
}

func (s *requestSlots) release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[id]--
	if s.active[id] == 0 {
		delete(s.active, id)
	}
	if s.limit > 0 {
		close(s.changed)
		s.changed = make(chan struct{})
	}
}
