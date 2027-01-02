package protocols

import (
	"errors"
	"io"
	"math"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type contentBlock struct {
	kind string
	args strings.Builder
}

type anthropicCount struct {
	value   int64
	present bool
	invalid bool
}

func parseAnthropicCount(v oif.Value) anthropicCount {
	if !wire.Present(v) {
		return anthropicCount{}
	}
	if n, ok := wire.Count(v); ok {
		return anthropicCount{value: n, present: true}
	}
	return anthropicCount{invalid: true}
}

func (c anthropicCount) count() (int64, bool, error) {
	if c.invalid {
		return 0, false, protocolError("invalid usage count")
	}
	return c.value, c.present, nil
}

type anthropicCacheCreation struct {
	invalid    bool
	five, hour anthropicCount
}

type anthropicServerTools struct {
	invalid bool
	counts  map[string]anthropicCount
}

type anthropicUsageState struct {
	input, output, thinking, cacheRead, cacheWrite anthropicCount
	cacheCreation                                  *anthropicCacheCreation
	serverTools                                    *anthropicServerTools
}

func parseAnthropicCacheCreation(v oif.Value) *anthropicCacheCreation {
	if v.Kind() != oif.Object {
		return &anthropicCacheCreation{invalid: true}
	}
	return &anthropicCacheCreation{
		five: parseAnthropicCount(wire.Field(v, "ephemeral_5m_input_tokens")),
		hour: parseAnthropicCount(wire.Field(v, "ephemeral_1h_input_tokens")),
	}
}

func parseAnthropicServerTools(v oif.Value) *anthropicServerTools {
	if v.Kind() != oif.Object {
		return &anthropicServerTools{invalid: true}
	}
	counts := make(map[string]anthropicCount, len(anthropicServerToolKeys))
	for _, pair := range anthropicServerToolKeys {
		if value, ok := v.Lookup(pair.key); ok {
			counts[pair.name] = parseAnthropicCount(value)
		}
	}
	return &anthropicServerTools{counts: counts}
}

func (st *anthropicUsageState) applyUsage(value oif.Value, delta, resetOutput bool) {
	if resetOutput {
		st.output = anthropicCount{}
	}
	for _, item := range [...]struct {
		key string
		dst *anthropicCount
	}{
		{"input_tokens", &st.input},
		{"cache_read_input_tokens", &st.cacheRead},
		{"cache_creation_input_tokens", &st.cacheWrite},
	} {
		if v, ok := value.Lookup(item.key); ok && (!delta || wire.Present(v)) {
			*item.dst = parseAnthropicCount(v)
		}
	}
	if v, ok := value.Lookup("output_tokens"); ok {
		st.output = parseAnthropicCount(v)
	}
	if details := wire.Field(value, "output_tokens_details"); wire.Present(details) {
		st.thinking = parseAnthropicCount(wire.Field(details, "thinking_tokens"))
	}
	if v, ok := value.Lookup("cache_creation"); ok && wire.Present(v) {
		st.cacheCreation = parseAnthropicCacheCreation(v)
	}
	if v, ok := value.Lookup("server_tool_use"); ok && wire.Present(v) {
		st.serverTools = parseAnthropicServerTools(v)
	}
}

func (st *anthropicUsageState) usage() (*wire.Usage, error) {
	input, hasInput, err := st.input.count()
	if err != nil {
		return nil, err
	}
	output, hasOutput, err := st.output.count()
	if err != nil {
		return nil, err
	}
	cached, hasCached, err := st.cacheRead.count()
	if err != nil {
		return nil, err
	}
	write, hasWrite, err := st.cacheWrite.count()
	if err != nil {
		return nil, err
	}
	if !hasInput || !hasOutput {
		return nil, nil
	}
	if input > math.MaxInt64-output {
		return nil, protocolError("usage count overflow")
	}
	u := &wire.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output}
	if thinking, reported, err := st.thinking.count(); err != nil {
		return nil, err
	} else if reported {
		u.ReasoningTokens = new(min(thinking, output))
	}
	if hasCached {
		if cached > math.MaxInt64-u.InputTokens-u.OutputTokens {
			return nil, protocolError("usage count overflow")
		}
		u.CachedInputTokens = &cached
		u.InputTokens += cached
	}
	if st.cacheCreation != nil {
		if st.cacheCreation.invalid {
			return nil, protocolError("expected response object")
		}
		detail, hasDetail := int64(0), false
		for _, item := range [...]struct {
			count anthropicCount
			slot  **int64
		}{
			{st.cacheCreation.five, &u.CacheWrite5MInputTokens},
			{st.cacheCreation.hour, &u.CacheWrite1HInputTokens},
		} {
			n, ok, err := item.count.count()
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			if n > math.MaxInt64-detail {
				return nil, protocolError("usage count overflow")
			}
			*item.slot = &n
			detail += n
			hasDetail = true
		}
		if hasDetail && !hasWrite {
			return nil, protocolError("cache write detail without total")
		}
		if detail > write {
			return nil, protocolError("cache write detail exceeds total")
		}
	}
	if hasWrite {
		u.CacheWriteInputTokens = &write
	}
	if write > math.MaxInt64-u.InputTokens-u.OutputTokens {
		return nil, protocolError("usage count overflow")
	}
	u.InputTokens += write
	u.TotalTokens = u.InputTokens + u.OutputTokens
	if st.serverTools != nil {
		if st.serverTools.invalid {
			return nil, protocolError("expected response object")
		}
		for name, state := range st.serverTools.counts {
			n, ok, err := state.count()
			if err != nil {
				return nil, err
			}
			if ok && n > 0 {
				if u.ToolCalls == nil {
					u.ToolCalls = map[string]int64{}
				}
				u.ToolCalls[name] = n
			}
		}
	}
	return u, nil
}

type anthropicStreamState struct {
	c               *wire.Completion
	limit           int
	quotedRoute     string
	native          bool
	started         bool
	sawMessageDelta bool
	done            bool
	blocks          map[int64]*contentBlock
	next            int64
	usage           anthropicUsageState
	retained        int
}

func (st *anthropicStreamState) apply(kind string, root oif.Value) error {
	switch kind {
	case "message_start":
		return st.applyMessageStart(root)
	case "content_block_start":
		return st.applyBlockStart(root)
	case "content_block_delta":
		return st.applyBlockDelta(root)
	case "content_block_stop":
		index, ok := wire.Count(wire.Field(root, "index"))
		block := st.blocks[index]
		if !ok || block == nil || st.sawMessageDelta {
			return protocolError("stop outside an active content block")
		}
		st.retained -= block.args.Len()
		delete(st.blocks, index)
	case "message_delta":
		return st.applyMessageDelta(root)
	case "message_stop":
		if !st.started {
			return protocolError("message stopped before completion")
		}
		if st.c.FinishReason == "" {
			st.c.FinishReason = "stop"
		}
		st.done = true
		st.c.UsageComplete = st.sawMessageDelta && st.c.Usage != nil
	default:
		if !st.started {
			return protocolError("event before message start")
		}
	}
	return nil
}

func (st *anthropicStreamState) applyMessageStart(root oif.Value) error {
	if st.started {
		return protocolError("duplicate message start")
	}
	m := wire.Field(root, "message")
	if m.Kind() != oif.Object || wire.StringValue(wire.Field(m, "role")) != "assistant" || wire.StringValue(wire.Field(m, "type")) != "message" {
		return protocolError("invalid message start")
	}
	st.started = true
	st.c.UpstreamID = strings.Clone(wire.StringValue(wire.Field(m, "id")))
	st.c.ProviderModel = strings.Clone(wire.StringValue(wire.Field(m, "model")))
	if uVal := wire.Field(m, "usage"); wire.Present(uVal) {
		if uVal.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		st.usage.applyUsage(uVal, false, false)
	}
	var err error
	st.c.Usage, err = st.usage.usage()
	return err
}

func (st *anthropicStreamState) applyBlockStart(root oif.Value) error {
	index, ok := wire.Count(wire.Field(root, "index"))
	if !st.started || st.sawMessageDelta || !ok || index < st.next {
		return protocolError("invalid content block start sequence")
	}
	if len(st.blocks) >= max(1, st.limit/32) {
		return protocolError("too many active content blocks")
	}
	st.next = index + 1
	block := wire.Field(root, "content_block")
	if block.Kind() != oif.Object {
		return protocolError("invalid content block")
	}
	kind := wire.StringValue(wire.Field(block, "type"))
	if kind == "tool_use" && (wire.StringValue(wire.Field(block, "id")) == "" || wire.StringValue(wire.Field(block, "name")) == "") {
		return protocolError("incomplete tool start")
	}
	state := &contentBlock{kind: strings.Clone(kind)}
	if kind == "tool_use" {
		input := wire.Field(block, "input")
		if wire.Present(input) {
			if input.Kind() != oif.Object {
				return protocolError("invalid tool input")
			}
			if input.Len() > 0 {
				state.args.WriteString(input.Raw())
				st.retained += state.args.Len()
			}
		}
	}
	if st.retained > st.limit {
		return wire.ErrEventTooLarge
	}
	st.blocks[index] = state
	return nil
}

func (st *anthropicStreamState) applyBlockDelta(root oif.Value) error {
	index, ok := wire.Count(wire.Field(root, "index"))
	block := st.blocks[index]
	if !st.started || st.sawMessageDelta || !ok || block == nil {
		return protocolError("delta outside an active content block")
	}
	delta := wire.Field(root, "delta")
	if delta.Kind() != oif.Object {
		return protocolError("invalid content delta")
	}
	switch wire.StringValue(wire.Field(delta, "type")) {
	case "text_delta":
		if block.kind != "text" {
			return protocolError("text delta for non-text block")
		}
		if wire.Field(delta, "text").Kind() != oif.String {
			return protocolError("invalid text delta")
		}
	case "input_json_delta":
		serverInput := st.native && block.kind != "tool_use" && strings.HasSuffix(block.kind, "_tool_use")
		if block.kind != "tool_use" && !serverInput {
			return protocolError("tool delta for non-tool block")
		}
		part, ok := wire.Field(delta, "partial_json").Chars()
		if !ok {
			return protocolError("invalid tool delta")
		}
		if serverInput {
			return nil
		}
		if st.retained+len(part) > st.limit {
			return wire.ErrEventTooLarge
		}
		st.retained += len(part)
		block.args.WriteString(part)
	}
	return nil
}

func (st *anthropicStreamState) applyMessageDelta(root oif.Value) error {
	if !st.started {
		return protocolError("message delta before message start")
	}
	delta := wire.Field(root, "delta")
	if delta.Kind() != oif.Object {
		return protocolError("invalid message delta")
	}
	stopVal := wire.Field(delta, "stop_reason")
	if reason := wire.StringValue(stopVal); reason != "" {
		st.c.FinishReason = anthropicFinish(reason)
	} else if wire.Present(stopVal) && stopVal.Kind() != oif.String {
		return protocolError("invalid stop reason")
	}
	uVal := wire.Field(root, "usage")
	if wire.Present(uVal) && uVal.Kind() != oif.Object {
		return protocolError("expected response object")
	}
	resetOutput := !st.sawMessageDelta
	st.sawMessageDelta = true
	if uVal.Kind() == oif.Object {
		st.usage.applyUsage(uVal, true, resetOutput)
	} else if resetOutput {
		st.usage.output = anthropicCount{}
	}
	var err error
	st.c.Usage, err = st.usage.usage()
	return err
}

func streamAnthropicEvents(r io.Reader, limit int, route string, emit wire.Emit, emitDoc docEmitter, observe func(oif.Event) error, keepalive func()) (*wire.Completion, error) {
	st := &anthropicStreamState{
		c: &wire.Completion{}, limit: limit, quotedRoute: wire.QuoteJSON(route),
		native: emitDoc == nil, blocks: map[int64]*contentBlock{},
	}
	var scratch oif.Parser
	needEvent := observe != nil
	sequence := uint64(0)
	err := sse.Decode(r, limit, func(frame sse.Frame) (parsed error) {
		doc, event, e := openai.ParseStreamFrame(&scratch, wire.Anthropic, frame, sequence, limit, needEvent)
		if e != nil {
			return e
		}
		sequence++
		var encoded []byte
		emitNow := false
		defer func() {
			parsed = finishObservedStreamFrame(event, doc, "", emitNow, encoded, observe, emit, emitDoc, parsed)
		}()
		root := doc.Root()
		if root.Kind() != oif.Object {
			return protocolError("invalid Anthropic event")
		}
		kind := wire.StringValue(wire.Field(root, "type"))
		if kind == "error" {
			if e := openai.ParseErrorBody([]byte(frame.Data)); e != nil {
				return e
			}
			return protocolError("invalid stream error")
		}
		if kind == "ping" {
			// A ping before message_start is dropped: relaying it would commit
			// the response and forfeit failover.
			switch {
			case !st.started:
			case emitDoc == nil:
				encoded = emitSortedObjectSSE(kind, doc.Raw(), root, "", "", false)
			case keepalive != nil:
				// Another dialect has no ping to relay.
				keepalive()
			}
			return nil
		}
		if err := st.apply(kind, root); err != nil {
			return err
		}
		if emitDoc != nil {
			emitNow = true
		} else if kind == "message_start" {
			msg := wire.Field(root, "message")
			msgBytes := wire.SortedJSON(doc.Raw(), msg, "model", st.quotedRoute, true, "")
			encoded = emitSortedObjectSSE(kind, doc.Raw(), root, "message", string(msgBytes), false)
		} else {
			encoded = emitSortedObjectSSE(kind, doc.Raw(), root, "", "", false)
		}
		if st.done {
			return errStreamDone
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStreamDone) {
		return st.c, streamError(err)
	}
	if !st.done {
		return st.c, &wire.ProtocolError{Detail: "stream ended before message_stop", Truncated: true}
	}
	return st.c, nil
}
