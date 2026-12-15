package egressproxy

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/platform/coordination"
)

const historyLimit = 100

type history struct {
	events      [historyLimit]protocol.BlockedOriginEvent
	next, count int
}

type blockedStore struct {
	mu      sync.Mutex
	prefix  string
	history map[string]*history
	shared  *coordination.Client
	notify  func(context.Context, string, protocol.BlockedOriginEvent)
}

func (b *blockedStore) record(ctx context.Context, id string, event protocol.BlockedOriginEvent) {
	b.mu.Lock()
	h := b.history[id]
	if h == nil {
		h = &history{}
		b.history[id] = h
	}
	h.events[h.next] = event
	h.next = (h.next + 1) % historyLimit
	h.count = min(h.count+1, historyLimit)
	b.mu.Unlock()
	if b.shared != nil {
		const push = `redis.call('LPUSH',KEYS[1],ARGV[1])
			redis.call('LTRIM',KEYS[1],0,ARGV[2])
			return redis.call('EXPIRE',KEYS[1],86400)`
		data, _ := json.Marshal(event)
		_, _ = b.shared.Do(ctx, "EVAL", push, "1", b.prefix+id, string(data), strconv.Itoa(historyLimit-1))
	}
	if b.notify != nil {
		b.notify(ctx, id, event)
	}
}

func (s *Server) BlockedOrigins(ctx context.Context, id string) []protocol.BlockedOriginEvent {
	b := &s.blocked
	if b.shared != nil {
		result, err := b.shared.Do(ctx, "LRANGE", b.prefix+id, "0", strconv.Itoa(historyLimit-1))
		if rows, ok := result.([]any); ok && err == nil {
			events := make([]protocol.BlockedOriginEvent, 0, len(rows))
			for _, row := range rows {
				data, ok := row.(string)
				var event protocol.BlockedOriginEvent
				if ok && json.Unmarshal([]byte(data), &event) == nil {
					events = append(events, event)
				}
			}
			return events
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.history[id]
	if h == nil {
		return nil
	}
	events := make([]protocol.BlockedOriginEvent, h.count)
	for i := range events {
		events[i] = h.events[(h.next+historyLimit-1-i)%historyLimit]
	}
	return events
}

func (s *Server) ClearBlockedOrigins(ctx context.Context, id string) {
	b := &s.blocked
	b.mu.Lock()
	delete(b.history, id)
	b.mu.Unlock()
	if b.shared != nil {
		_, _ = b.shared.Do(ctx, "DEL", b.prefix+id)
	}
}
