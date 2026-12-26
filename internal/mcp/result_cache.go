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
