package mcp

import (
	"bytes"
	"container/list"
	"slices"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
)

type resultCache struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List // oldest retention first, since every entry has the same TTL
}

func cloneResourceContents(resource *upstream.ResourceContents) *upstream.ResourceContents {
	if resource == nil {
		return nil
	}
	return &upstream.ResourceContents{
		URI:      resource.URI,
		MimeType: resource.MimeType,
		Text:     ptr.Clone(resource.Text),
		Blob:     ptr.Clone(resource.Blob),
		Meta:     bytes.Clone(resource.Meta),
	}
}

func cloneResourceIcons(icons []upstream.ResourceIcon) []upstream.ResourceIcon {
	if icons == nil {
		return nil
	}
	cloned := make([]upstream.ResourceIcon, len(icons))
	for i, icon := range icons {
		cloned[i] = upstream.ResourceIcon{
			Src:      icon.Src,
			MimeType: icon.MimeType,
			Sizes:    slices.Clone(icon.Sizes),
			Theme:    icon.Theme,
		}
	}
	return cloned
}

func cloneToolContent(content []upstream.ToolContent) []upstream.ToolContent {
	if content == nil {
		return nil
	}
	cloned := make([]upstream.ToolContent, len(content))
	for i, block := range content {
		block.Resource = cloneResourceContents(block.Resource)
		block.Size = ptr.Clone(block.Size)
		block.Icons = cloneResourceIcons(block.Icons)
		block.Annotations = bytes.Clone(block.Annotations)
		block.Meta = bytes.Clone(block.Meta)
		cloned[i] = block
	}
	return cloned
}

func cloneToolResult(result upstream.ToolResult) upstream.ToolResult {
	return upstream.ToolResult{
		Content:           cloneToolContent(result.Content),
		StructuredContent: bytes.Clone(result.StructuredContent),
		IsError:           result.IsError,
		Meta:              bytes.Clone(result.Meta),
	}
}

type retainedResult struct {
	id      string
	result  upstream.ToolResult
	expires time.Time
}

func (s *resultCache) retain(attemptID string, result upstream.ToolResult, now time.Time) {
	// Publish an immutable copy. Readers may still be cloning it after eviction.
	entry := &retainedResult{id: attemptID, result: cloneToolResult(result), expires: now.Add(retainedResultTTL)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]*list.Element)
	}
	for front := s.order.Front(); front != nil; front = s.order.Front() {
		oldest, _ := front.Value.(*retainedResult)
		if oldest.expires.After(now) {
			break
		}
		delete(s.entries, oldest.id)
		s.order.Remove(front)
	}
	if node := s.entries[attemptID]; node != nil {
		node.Value = entry
		s.order.MoveToBack(node)
		return
	}
	if len(s.entries) >= maxRetainedResults {
		oldest, _ := s.order.Remove(s.order.Front()).(*retainedResult)
		delete(s.entries, oldest.id)
	}
	s.entries[attemptID] = s.order.PushBack(entry)
}

func (s *resultCache) find(attemptID string, now time.Time) (upstream.ToolResult, bool) {
	s.mu.Lock()
	node := s.entries[attemptID]
	if node == nil {
		s.mu.Unlock()
		return upstream.ToolResult{}, false
	}
	entry, _ := node.Value.(*retainedResult)
	if !entry.expires.After(now) {
		delete(s.entries, attemptID)
		s.order.Remove(node)
		s.mu.Unlock()
		return upstream.ToolResult{}, false
	}
	s.mu.Unlock()
	return cloneToolResult(entry.result), true
}
