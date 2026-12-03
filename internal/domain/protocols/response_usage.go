package protocols

import (
	"encoding/json"
	"math"
	"strconv"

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
	fields, err := optionalObject(raw)
	if err != nil {
		return nil, err
	}
	return nativeUsage(fields, "gemini")
}

func nativeUsage(f Object, family string) (*wire.Usage, error) {
	if f == nil {
		return nil, nil
	}
	in, out, total, cached, reason := "input_tokens", "output_tokens", "", "cache_read_input_tokens", ""
	if family == "gemini" {
		in, out, total, cached, reason = "promptTokenCount", "candidatesTokenCount", "totalTokenCount", "cachedContentTokenCount", "thoughtsTokenCount"
	}
	for _, k := range [...]string{in, out, total, cached, reason, "cache_creation_input_tokens"} {
		if k != "" && present(f[k]) {
			if _, ok := count(f[k]); !ok {
				return nil, protocolError("invalid usage count")
			}
		}
	}
	i, hasIn := count(f[in])
	o, hasOut := count(f[out])
	if family == "gemini" && hasIn && !present(f[out]) {
		hasOut = true
	}
	if !hasIn || !hasOut {
		return nil, nil
	}
	if i > math.MaxInt64-o {
		return nil, protocolError("usage count overflow")
	}
	u := &wire.Usage{InputTokens: i, OutputTokens: o, TotalTokens: i + o}
	if n, ok := count(f[cached]); ok {
		if family == "gemini" && n > i {
			return nil, protocolError("cachedContentTokenCount exceeds promptTokenCount")
		}
		u.CachedInputTokens = &n
		if family == "anthropic" {
			if n > math.MaxInt64-u.InputTokens-u.OutputTokens {
				return nil, protocolError("usage count overflow")
			}
			u.InputTokens += n
		}
	}
	if family == "anthropic" {
		if err := applyAnthropicUsageExtras(u, f); err != nil {
			return nil, err
		}
	}
	if n, ok := count(f[reason]); ok {
		u.ReasoningTokens = &n
		if n > math.MaxInt64-u.InputTokens-u.OutputTokens {
			return nil, protocolError("usage count overflow")
		}
		u.OutputTokens += n
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if n, ok := count(f[total]); ok {
		u.TotalTokens = n
	}
	if family == "gemini" {
		if value := f["toolUsePromptTokenCount"]; present(value) {
			n, ok := count(value)
			if !ok {
				return nil, protocolError("invalid usage count")
			}
			if err := addGeminiToolInput(u, n, present(f[total])); err != nil {
				return nil, err
			}
		}
		if e := geminiUsageDetails(u, f); e != nil {
			return nil, e
		}
	}
	return u, nil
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

func applyAnthropicUsageExtras(u *wire.Usage, f Object) error {
	n, hasCreation := count(f["cache_creation_input_tokens"])
	creation, e := optionalObject(f["cache_creation"])
	if e != nil {
		return e
	}
	if creation != nil {
		detail, hasDetail := int64(0), false
		for _, pair := range [...]struct {
			field string
			slot  **int64
		}{
			{"ephemeral_5m_input_tokens", &u.CacheWrite5MInputTokens},
			{"ephemeral_1h_input_tokens", &u.CacheWrite1HInputTokens},
		} {
			if v, ok := count(creation[pair.field]); ok {
				if v > math.MaxInt64-detail {
					return protocolError("usage count overflow")
				}
				*pair.slot = &v
				detail += v
				hasDetail = true
			} else if present(creation[pair.field]) {
				return protocolError("invalid usage count")
			}
		}
		if hasDetail && !hasCreation {
			return protocolError("cache write detail without total")
		}
		if detail > n {
			return protocolError("cache write detail exceeds total")
		}
	}
	if hasCreation {
		u.CacheWriteInputTokens = &n
	}
	if n > math.MaxInt64-u.InputTokens-u.OutputTokens {
		return protocolError("usage count overflow")
	}
	u.InputTokens += n
	u.TotalTokens = u.InputTokens + u.OutputTokens
	tools, e := optionalObject(f["server_tool_use"])
	if e != nil {
		return e
	}
	if tools != nil {
		for _, pair := range anthropicServerToolKeys {
			if v, ok := count(tools[pair.key]); ok {
				if v > 0 {
					if u.ToolCalls == nil {
						u.ToolCalls = map[string]int64{}
					}
					u.ToolCalls[pair.name] = v
				}
			} else if present(tools[pair.key]) {
				return protocolError("invalid usage count")
			}
		}
	}
	return nil
}

type geminiTokenDetail struct {
	Modality   string `json:"modality"`
	TokenCount int64  `json:"tokenCount"`
}

func geminiDetailCounts(detail []geminiTokenDetail) (audio, image int64, err error) {
	for _, entry := range detail {
		switch entry.Modality {
		case "AUDIO":
			if entry.TokenCount > math.MaxInt64-audio {
				return 0, 0, protocolError("usage count overflow")
			}
			audio += entry.TokenCount
		case "IMAGE", "VIDEO":
			if entry.TokenCount > math.MaxInt64-image {
				return 0, 0, protocolError("usage count overflow")
			}
			image += entry.TokenCount
		}
	}
	return audio, image, nil
}

func geminiUsageDetails(u *wire.Usage, f Object) error {
	details := [...]struct {
		name         string
		audio, image **int64
	}{
		{"promptTokensDetails", &u.AudioInputTokens, &u.ImageInputTokens},
		{"cacheTokensDetails", &u.CachedAudioInputTokens, &u.CachedImageInputTokens},
		{"candidatesTokensDetails", &u.AudioOutputTokens, &u.ImageOutputTokens},
		{"responseTokensDetails", &u.AudioOutputTokens, &u.ImageOutputTokens},
	}
	for _, slot := range details {
		if !present(f[slot.name]) {
			continue
		}
		var detail []geminiTokenDetail
		if err := json.Unmarshal(f[slot.name], &detail); err != nil {
			return protocolError("invalid usage modality detail")
		}
		for _, entry := range detail {
			if entry.TokenCount < 0 {
				return protocolError("invalid usage count")
			}
		}
		audio, image, countErr := geminiDetailCounts(detail)
		if countErr != nil {
			return countErr
		}
		if audio > 0 {
			*slot.audio = &audio
		}
		if image > 0 {
			*slot.image = &image
		}
	}
	return nil
}
