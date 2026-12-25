package mcp

import (
	"bytes"
	"slices"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
)

type resultCache struct {
	mu      sync.Mutex
	entries map[string]retainedResult
}

func cloneToolContent(item upstream.ToolContent) upstream.ToolContent {
	cloned := item
	if item.Resource != nil {
		cloned.Resource = &upstream.ResourceContents{
			URI:      item.Resource.URI,
			MimeType: item.Resource.MimeType,
			Text:     ptr.Clone(item.Resource.Text),
			Blob:     ptr.Clone(item.Resource.Blob),
			Meta:     bytes.Clone(item.Resource.Meta),
		}
	}
	cloned.Size = ptr.Clone(item.Size)
	if item.Icons != nil {
		cloned.Icons = make([]upstream.ResourceIcon, len(item.Icons))
		for i, icon := range item.Icons {
			cloned.Icons[i] = upstream.ResourceIcon{
				Src:      icon.Src,
				MimeType: icon.MimeType,
				Sizes:    slices.Clone(icon.Sizes),
				Theme:    icon.Theme,
			}
		}
	}
	cloned.Annotations = bytes.Clone(item.Annotations)
	cloned.Meta = bytes.Clone(item.Meta)
	return cloned
}

func cloneToolResult(result upstream.ToolResult) upstream.ToolResult {
	var content []upstream.ToolContent
	if result.Content != nil {
		content = make([]upstream.ToolContent, len(result.Content))
		for i, item := range result.Content {
			content[i] = cloneToolContent(item)
		}
	}
	return upstream.ToolResult{Content: content, StructuredContent: bytes.Clone(result.StructuredContent), IsError: result.IsError}
}

type retainedResult struct {
	result  upstream.ToolResult
	expires time.Time
}

func (s *resultCache) retain(attemptID string, result upstream.ToolResult, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]retainedResult)
	}
	for id, entry := range s.entries {
		if !entry.expires.After(now) {
			delete(s.entries, id)
		}
	}
	if _, kept := s.entries[attemptID]; !kept && len(s.entries) >= maxRetainedResults {
		oldestID, oldestExpiry := "", time.Time{}
		for id, entry := range s.entries {
			if oldestID == "" || entry.expires.Before(oldestExpiry) {
				oldestID, oldestExpiry = id, entry.expires
			}
		}
		delete(s.entries, oldestID)
	}
	s.entries[attemptID] = retainedResult{result: cloneToolResult(result), expires: now.Add(retainedResultTTL)}
}

func (s *resultCache) find(attemptID string, now time.Time) (upstream.ToolResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[attemptID]
	if !ok {
		return upstream.ToolResult{}, false
	}
	if !entry.expires.After(now) {
		delete(s.entries, attemptID)
		return upstream.ToolResult{}, false
	}
	return cloneToolResult(entry.result), true
}
