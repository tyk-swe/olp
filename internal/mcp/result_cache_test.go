package mcp

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/mcp/upstream"
)

func TestResultCacheEviction(t *testing.T) {
	var cache resultCache
	now := time.Now()
	for i := range maxRetainedResults {
		cache.retain(strconv.Itoa(i), upstream.ToolResult{}, now)
	}
	cache.retain("0", upstream.ToolResult{IsError: true}, now.Add(time.Minute))
	cache.retain("new", upstream.ToolResult{}, now.Add(time.Minute))
	if _, ok := cache.find("1", now.Add(time.Minute)); ok {
		t.Fatal("oldest entry survived eviction")
	}
	expiry := now.Add(retainedResultTTL)
	if got, ok := cache.find("0", expiry); !ok || !got.IsError {
		t.Fatal("refreshed result unavailable")
	}
	if _, ok := cache.find("2", expiry); ok {
		t.Fatal("expired result available")
	}
	cache.retain("last", upstream.ToolResult{}, expiry)
	if len(cache.entries) != 3 {
		t.Fatalf("retained %d, expected 3", len(cache.entries))
	}
	if _, ok := cache.find("0", expiry.Add(time.Minute)); ok {
		t.Fatal("refreshed entry retained beyond TTL")
	}
}

func TestResultCacheConcurrentCopies(t *testing.T) {
	var cache resultCache
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				now := time.Now()
				src := upstream.ToolResult{Content: []upstream.ToolContent{{Meta: []byte("{}")}}}
				cache.retain("id", src, now)
				src.Content[0].Meta[0] = '!'
				found, ok := cache.find("id", now)
				if !ok || string(found.Content[0].Meta) != "{}" {
					t.Error("result mutated")
					return
				}
				found.Content[0].Meta[0] = '!'
			}
		})
	}
	wg.Wait()
	got, ok := cache.find("id", time.Now())
	if !ok || string(got.Content[0].Meta) != "{}" {
		t.Fatal("find aliased cached value")
	}
}

func BenchmarkResultCacheRetainFull(b *testing.B) {
	var cache resultCache
	now := time.Now()
	ids := make([]string, maxRetainedResults*2)
	for i := range ids {
		ids[i] = strconv.Itoa(i)
		cache.retain(ids[i], upstream.ToolResult{}, now)
	}
	i := 0
	for b.Loop() {
		cache.retain(ids[i], upstream.ToolResult{}, now)
		i = (i + 1) % len(ids)
	}
}
