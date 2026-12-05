package codecloak

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
)

var (
	unexpectedBetasRe  = regexp.MustCompile("(?i)unexpected values?(?:\\(s\\))?\\s+((?:`[^`]+`[,\\s]*(?:and\\s+)?)+)for the\\s+`anthropic[-_]beta`")
	backquotedBetaRe   = regexp.MustCompile("`([^`]+)`")
	unsupportedBetasRe = regexp.MustCompile(`(?i)unsupported beta headers?(?:\(s\))?:\s*([a-z0-9][a-z0-9._-]*(?:\s*,\s*[a-z0-9][a-z0-9._-]*)*)`)
)

type betaSuppressionCache struct {
	mu      sync.RWMutex
	refused map[string]map[string]bool
}

func newBetaSuppressionCache() *betaSuppressionCache {
	return &betaSuppressionCache{
		refused: make(map[string]map[string]bool),
	}
}

func (c *betaSuppressionCache) RecordRefusal(upstreamKey string, status int, errBody []byte) []string {
	if c == nil || status != http.StatusBadRequest || len(errBody) == 0 {
		return nil
	}
	upstreamKey = strings.TrimSpace(upstreamKey)
	if upstreamKey == "" {
		return nil
	}
	named := extractRefusedBetas(errBody)
	if len(named) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refused == nil {
		c.refused = make(map[string]map[string]bool)
	}
	set := c.refused[upstreamKey]
	if set == nil {
		set = make(map[string]bool)
		c.refused[upstreamKey] = set
	}
	var fresh []string
	for _, b := range named {
		if !set[b] {
			set[b] = true
			fresh = append(fresh, b)
		}
	}
	return fresh
}

func (c *betaSuppressionCache) Suppressed(upstreamKey string) []string {
	if c == nil {
		return nil
	}
	upstreamKey = strings.TrimSpace(upstreamKey)
	if upstreamKey == "" {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	set := c.refused[upstreamKey]
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for b := range set {
		out = append(out, b)
	}
	slices.Sort(out)
	return out
}

func (c *betaSuppressionCache) Filter(upstreamKey string, betas []string) []string {
	if c == nil || upstreamKey == "" || len(betas) == 0 {
		return betas
	}
	c.mu.RLock()
	set := c.refused[strings.TrimSpace(upstreamKey)]
	if len(set) == 0 {
		c.mu.RUnlock()
		return betas
	}
	out := make([]string, 0, len(betas))
	for _, b := range betas {
		trimmed := strings.TrimSpace(b)
		if trimmed != "" && !set[trimmed] {
			out = append(out, trimmed)
		}
	}
	c.mu.RUnlock()
	return out
}

func (e *Engine) suppressedBetas(upstreamKey string) []string {
	if e == nil || e.betaGuard == nil {
		return nil
	}
	return e.betaGuard.Suppressed(upstreamKey)
}

func extractRefusedBetas(errBody []byte) []string {
	var raw []string
	if m := unexpectedBetasRe.FindSubmatch(errBody); m != nil {
		for _, q := range backquotedBetaRe.FindAllSubmatch(m[1], -1) {
			raw = append(raw, string(q[1]))
		}
	} else if m := unsupportedBetasRe.FindSubmatch(errBody); m != nil {
		raw = strings.Split(string(m[1]), ",")
	}
	var out []string
	for _, b := range raw {
		b = strings.TrimSpace(b)
		if b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}
