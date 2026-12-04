package protocols

import (
	"encoding/json"
	"math"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func count(v json.RawMessage) (int64, bool) {
	if !present(v) {
		return 0, false
	}
	n, e := strconv.ParseInt(string(v), 10, 64)
	return n, e == nil && n >= 0
}

func position(v json.RawMessage) (int, bool) {
	if !present(v) {
		return 0, false
	}
	n, e := strconv.Atoi(string(v))
	return n, e == nil && n >= 0
}

func GeminiUsage(raw json.RawMessage) (*wire.Usage, error) {
	if !present(raw) {
		return nil, nil
	}
	doc, err := oif.ParseJSON(raw, oif.Limits{MaxBytes: len(raw)})
	if err != nil {
		return nil, protocolError("expected response object")
	}
	return geminiUsageValue(doc.Root())
}

func anthropicUsageFromObject(fields Object) (*wire.Usage, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, protocolError("expected response object")
	}
	doc, err := oif.ParseJSON(data, oif.Limits{MaxBytes: len(data)})
	if err != nil {
		return nil, protocolError("expected response object")
	}
	return anthropicUsageValue(doc.Root())
}

func addGeminiToolInput(u *wire.Usage, tokens int64, reportedTotal bool) error {
	if tokens > math.MaxInt64-u.InputTokens-u.OutputTokens {
		return protocolError("usage count overflow")
	}
	u.InputTokens += tokens
	if !reportedTotal {
		u.TotalTokens += tokens
	}
	return nil
}

var anthropicServerToolKeys = [...]struct {
	key  string
	name string
}{
	{"web_search_requests", "web_search"},
	{"web_fetch_requests", "web_fetch"},
}
