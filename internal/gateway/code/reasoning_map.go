package code

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var effortPointers = map[wire.Format]string{
	wire.Anthropic: "/output_config/effort",
	wire.Responses: "/reasoning/effort",
	wire.Chat:      "/reasoning_effort",
}

func reasoningChanges(doc oif.Document, client, target wire.Format) []oif.Change {
	path := cmp.Or(effortPointers[client], "/reasoning_effort")
	explicit, _ := doc.Lookup(path)
	level, _ := explicit.Text()
	if client == wire.Anthropic && target != wire.Anthropic && !wire.Present(explicit) {
		thinking, _ := doc.Lookup("/thinking/type")
		budget, _ := doc.Lookup("/thinking/budget_tokens")
		tokens, valid := wire.Count(budget)
		if wire.StringValue(thinking) == "enabled" && valid && tokens >= 1024 {
			effort := strconv.Quote(nearestReasoning(target, budgetLevel(tokens)))
			config, _ := doc.Lookup("/output_config")
			if !wire.Present(config) {
				return []oif.Change{mappedField("/output_config", `{"effort":`+effort+`}`)}
			}
			return []oif.Change{mappedField(path, effort)}
		}
	}
	if mapped := nearestReasoning(target, level); mapped != level {
		return []oif.Change{mappedField(path, strconv.Quote(mapped))}
	}
	return nil
}

func budgetLevel(tokens int64) string {
	switch {
	case tokens < 4096:
		return "low"
	case tokens < 16384:
		return "medium"
	case tokens < 32768:
		return "high"
	default:
		return "xhigh"
	}
}

func nearestReasoning(target wire.Format, level string) string {
	levels := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	index := slices.Index(levels, level)
	if index < 0 || protocols.SupportsReasoningLevel(target, level) {
		return level
	}
	for _, candidate := range slices.Backward(levels[:index]) {
		if protocols.SupportsReasoningLevel(target, candidate) {
			return candidate
		}
	}
	for _, candidate := range levels[index+1:] {
		if protocols.SupportsReasoningLevel(target, candidate) {
			return candidate
		}
	}
	return level
}
