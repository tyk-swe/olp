package protocols

import (
	"errors"
	"io"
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

type anthropicStreamState struct {
	c               *wire.Completion
	limit           int
	quotedRoute     string
	started         bool
	sawMessageDelta bool
	done            bool
	blocks          map[int64]*contentBlock
	next            int64
	usage           Object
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
		index, ok := valueCount(field(root, "index"))
		block := st.blocks[index]
		if !ok || block == nil || st.sawMessageDelta {
			return protocolError("stop outside an active content block")
		}
		if block.kind == "tool_use" && block.args.Len() != 0 {
			if _, e := object([]byte(block.args.String())); e != nil {
				return protocolError("incomplete tool arguments")
			}
		}
		st.retained -= block.args.Len()
		delete(st.blocks, index)
	case "message_delta":
		return st.applyMessageDelta(root)
	case "message_stop":
		if st.c.FinishReason == "" || len(st.blocks) > 0 {
			return protocolError("message stopped before completion")
		}
		st.done = true
		st.c.UsageComplete = st.c.Usage != nil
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
	m := field(root, "message")
	if m.Kind() != oif.Object || valueStr(field(m, "role")) != "assistant" || valueStr(field(m, "type")) != "message" {
		return protocolError("invalid message start")
	}
	st.started = true
	st.c.UpstreamID = strings.Clone(valueStr(field(m, "id")))
	st.c.ProviderModel = strings.Clone(valueStr(field(m, "model")))
	if uVal := field(m, "usage"); presentValue(uVal) {
		if uVal.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		for i := range uVal.Len() {
			mem := uVal.MemberAt(i)
			st.usage[strings.Clone(mem.Name)] = mem.Value.Bytes()
		}
	}
	var err error
	st.c.Usage, err = anthropicUsageFromObject(st.usage)
	return err
}

func (st *anthropicStreamState) applyBlockStart(root oif.Value) error {
	index, ok := valueCount(field(root, "index"))
	if !st.started || st.sawMessageDelta || !ok || index != st.next {
		return protocolError("invalid content block start sequence")
	}
	if len(st.blocks) >= max(1, st.limit/32) {
		return protocolError("too many active content blocks")
	}
	st.next++
	block := field(root, "content_block")
	if block.Kind() != oif.Object {
		return protocolError("invalid content block")
	}
	kind := valueStr(field(block, "type"))
	if kind == "tool_use" && (valueStr(field(block, "id")) == "" || valueStr(field(block, "name")) == "") {
		return protocolError("incomplete tool start")
	}
	state := &contentBlock{kind: strings.Clone(kind)}
	if kind == "tool_use" {
		input := field(block, "input")
		if input.Kind() != oif.Object {
			return protocolError("invalid tool input")
		}
		if input.Len() > 0 {
			state.args.WriteString(input.Raw())
			st.retained += state.args.Len()
		}
	} else if kind != "text" {
		state.kind = ""
	}
	if st.retained > st.limit {
		return wire.ErrEventTooLarge
	}
	st.blocks[index] = state
	return nil
}

func (st *anthropicStreamState) applyBlockDelta(root oif.Value) error {
	index, ok := valueCount(field(root, "index"))
	block := st.blocks[index]
	if !st.started || st.sawMessageDelta || !ok || block == nil {
		return protocolError("delta outside an active content block")
	}
	delta := field(root, "delta")
	if delta.Kind() != oif.Object {
		return protocolError("invalid content delta")
	}
	switch valueStr(field(delta, "type")) {
	case "text_delta":
		if block.kind != "text" {
			return protocolError("text delta for non-text block")
		}
		if field(delta, "text").Kind() != oif.String {
			return protocolError("invalid text delta")
		}
	case "input_json_delta":
		if block.kind != "tool_use" {
			return protocolError("tool delta for non-tool block")
		}
		part, ok := field(delta, "partial_json").Chars()
		if !ok {
			return protocolError("invalid tool delta")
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
	if !st.started || len(st.blocks) > 0 {
		return protocolError("message delta before blocks finish")
	}
	delta := field(root, "delta")
	if delta.Kind() != oif.Object {
		return protocolError("invalid message delta")
	}
	stopVal := field(delta, "stop_reason")
	if reason := valueStr(stopVal); reason != "" {
		st.c.FinishReason = anthropicFinish(reason)
	} else if presentValue(stopVal) {
		return protocolError("invalid stop reason")
	}
	uVal := field(root, "usage")
	if presentValue(uVal) && uVal.Kind() != oif.Object {
		return protocolError("expected response object")
	}
	if !st.sawMessageDelta {
		delete(st.usage, "output_tokens")
	}
	st.sawMessageDelta = true
	if uVal.Kind() == oif.Object {
		for _, key := range [...]string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens", "cache_creation", "server_tool_use"} {
			if value, exists := uVal.Lookup(key); exists && (key == "output_tokens" || presentValue(value)) {
				st.usage[key] = value.Bytes()
			}
		}
	}
	var err error
	st.c.Usage, err = anthropicUsageFromObject(st.usage)
	return err
}

func streamAnthropicEvents(r io.Reader, limit int, route string, emit wire.Emit, emitDoc docEmitter, observe func(oif.Event) error) (*wire.Completion, error) {
	st := &anthropicStreamState{
		c: &wire.Completion{}, limit: limit, quotedRoute: quoteJSONString(route),
		blocks: map[int64]*contentBlock{}, usage: Object{},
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
		kind := valueStr(field(root, "type"))
		if frame.Event != nil && *frame.Event != kind {
			return protocolError("event name disagrees with type")
		}
		if kind == "error" {
			if e := openai.ParseErrorBody([]byte(frame.Data)); e != nil {
				return e
			}
			return protocolError("invalid stream error")
		}
		if kind == "ping" {
			return nil
		}
		if err := st.apply(kind, root); err != nil {
			return err
		}
		if emitDoc != nil {
			emitNow = true
		} else if kind == "message_start" {
			msg := field(root, "message")
			msgBytes := emitSortedObjectBytes(doc.Raw(), msg, "model", st.quotedRoute, true)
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
