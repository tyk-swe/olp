package protocols

import (
	"bytes"
	"math"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func emitSortedObjectSSE(event, raw string, root oif.Value, replaceKey, replacement string, setIfAbsent bool) []byte {
	extra := len(replacement) + 24
	if event != "" {
		extra += len(event) + 8
	}
	out := make([]byte, 0, len(raw)+extra)
	if event != "" {
		out = append(out, "event: "...)
		out = append(out, event...)
		out = append(out, '\n')
	}
	out = append(out, "data: "...)
	dataStart := len(out)
	out = wire.AppendSortedJSON(out, raw, root, replaceKey, replacement, setIfAbsent, "")
	if bytes.IndexByte(out[dataStart:], '\n') >= 0 || bytes.IndexByte(out[dataStart:], '\r') >= 0 {
		return wire.SSEFrame(event, string(out[dataStart:]))
	}
	return append(out, '\n', '\n')
}

func geminiUsageValue(usageVal oif.Value) (*wire.Usage, error) {
	if !wire.Present(usageVal) {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	for _, k := range [...]string{"promptTokenCount", "candidatesTokenCount", "totalTokenCount", "cachedContentTokenCount", "thoughtsTokenCount", "cache_creation_input_tokens"} {
		if v := wire.Field(usageVal, k); wire.Present(v) {
			if _, ok := wire.Count(v); !ok {
				return nil, protocolError("invalid usage count")
			}
		}
	}
	i, hasIn := wire.Count(wire.Field(usageVal, "promptTokenCount"))
	outVal := wire.Field(usageVal, "candidatesTokenCount")
	o, hasOut := wire.Count(outVal)
	if hasIn && !wire.Present(outVal) {
		hasOut = true
	}
	if !hasIn || !hasOut {
		return nil, nil
	}
	if i > math.MaxInt64-o {
		return nil, protocolError("usage count overflow")
	}
	u := &wire.Usage{InputTokens: i, OutputTokens: o, TotalTokens: i + o}
	if n, ok := wire.Count(wire.Field(usageVal, "cachedContentTokenCount")); ok {
		if n > i {
			return nil, protocolError("cachedContentTokenCount exceeds promptTokenCount")
		}
		u.CachedInputTokens = &n
	}
	if n, ok := wire.Count(wire.Field(usageVal, "thoughtsTokenCount")); ok {
		u.ReasoningTokens = &n
		if n > math.MaxInt64-u.InputTokens-u.OutputTokens {
			return nil, protocolError("usage count overflow")
		}
		u.OutputTokens += n
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if n, ok := wire.Count(wire.Field(usageVal, "totalTokenCount")); ok {
		u.TotalTokens = n
	}
	if tool := wire.Field(usageVal, "toolUsePromptTokenCount"); wire.Present(tool) {
		n, ok := wire.Count(tool)
		if !ok {
			return nil, protocolError("invalid usage count")
		}
		if err := addGeminiToolInput(u, n, wire.Present(wire.Field(usageVal, "totalTokenCount"))); err != nil {
			return nil, err
		}
	}
	if err := geminiUsageDetailsValue(u, usageVal); err != nil {
		return nil, err
	}
	return u, nil
}

func geminiUsageDetailsValue(u *wire.Usage, usageVal oif.Value) error {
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
		arrVal := wire.Field(usageVal, slot.name)
		if !wire.Present(arrVal) {
			continue
		}
		if arrVal.Kind() != oif.Array {
			return protocolError("invalid usage modality detail")
		}
		var audio, image int64
		for i := range arrVal.Len() {
			entry := arrVal.Elem(i)
			if entry.Kind() != oif.Object {
				return protocolError("invalid usage modality detail")
			}
			countVal := wire.Field(entry, "tokenCount")
			var tokenCount int64
			if wire.Present(countVal) {
				n, ok := wire.Count(countVal)
				if !ok {
					if countVal.Kind() == oif.Number {
						return protocolError("invalid usage count")
					}
					return protocolError("invalid usage modality detail")
				}
				tokenCount = n
			}
			modVal := wire.Field(entry, "modality")
			if wire.Present(modVal) && modVal.Kind() != oif.String {
				return protocolError("invalid usage modality detail")
			}
			switch wire.StringValue(modVal) {
			case "AUDIO":
				if tokenCount > math.MaxInt64-audio {
					return protocolError("usage count overflow")
				}
				audio += tokenCount
			case "IMAGE", "VIDEO":
				if tokenCount > math.MaxInt64-image {
					return protocolError("usage count overflow")
				}
				image += tokenCount
			}
		}
		if audio > 0 {
			a := audio
			*slot.audio = &a
		}
		if image > 0 {
			im := image
			*slot.image = &im
		}
	}
	return nil
}

func geminiGroundingQueriesValue(candidates oif.Value) (int64, error) {
	if !wire.Present(candidates) {
		return 0, nil
	}
	if candidates.Kind() != oif.Array {
		return 0, protocolError("invalid candidates")
	}
	var queries int64
	for i := range candidates.Len() {
		cand := candidates.Elem(i)
		if cand.Kind() != oif.Object {
			return 0, protocolError("invalid candidates")
		}
		gm := wire.Field(cand, "groundingMetadata")
		if !wire.Present(gm) {
			continue
		}
		if gm.Kind() != oif.Object {
			return 0, protocolError("invalid candidates")
		}
		q := wire.Field(gm, "webSearchQueries")
		if !wire.Present(q) {
			continue
		}
		if q.Kind() != oif.Array {
			return 0, protocolError("invalid candidates")
		}
		queries += int64(q.Len())
	}
	return queries, nil
}

func bedrockUsageValue(u oif.Value) (*wire.Usage, error) {
	if !wire.Present(u) {
		return nil, nil
	}
	if u.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	obs, err := observedBedrockUsage(u, converseUsageNames, false, false)
	if err != nil {
		return nil, err
	}
	if !obs.InputPresent || !obs.OutputPresent {
		return nil, protocolError("invalid Bedrock usage")
	}
	return obs.Value, nil
}
