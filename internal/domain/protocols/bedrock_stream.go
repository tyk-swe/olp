package protocols

import (
	"errors"
	"io"
	"strings"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type bedrockStreamParser struct {
	c        *wire.Completion
	limit    int
	started  bool
	stopped  bool
	blocks   map[int64]*contentBlock
	retained int
}

func (p *bedrockStreamParser) apply(kind string, root oif.Value) error {
	switch kind {
	case "messageStart":
		if p.started || wire.StringValue(wire.Field(root, "role")) != "assistant" {
			return protocolError("invalid Converse start")
		}
		p.started = true
	case "contentBlockStart":
		index, ok := wire.Count(wire.Field(root, "contentBlockIndex"))
		if !p.started || p.stopped || !ok || p.blocks[index] != nil || len(p.blocks) >= max(1, p.limit/32) {
			return protocolError("invalid Converse block start")
		}
		p.blocks[index] = &contentBlock{}
	case "contentBlockDelta":
		return p.applyDelta(root)
	case "contentBlockStop":
		index, ok := wire.Count(wire.Field(root, "contentBlockIndex"))
		block := p.blocks[index]
		if !ok || block == nil || p.stopped {
			return protocolError("invalid Converse block stop")
		}
		p.retained -= block.args.Len()
		delete(p.blocks, index)
	case "messageStop":
		stopReason := wire.StringValue(wire.Field(root, "stopReason"))
		if !p.started || p.stopped || len(p.blocks) > 0 || stopReason == "" {
			return protocolError("invalid Converse stop")
		}
		p.stopped = true
		p.c.FinishReason = bedrockFinish(stopReason)
		if p.c.Usage != nil {
			p.c.UsageComplete = true
		}
	case "metadata":
	default:
		if strings.HasSuffix(kind, "Exception") {
			return &wire.UpstreamError{Code: kind, Message: "Bedrock stream failed"}
		}
	}
	return nil
}

func (p *bedrockStreamParser) applyDelta(root oif.Value) error {
	index, ok := wire.Count(wire.Field(root, "contentBlockIndex"))
	if !p.started || p.stopped || !ok {
		return protocolError("invalid Converse delta")
	}
	block := p.blocks[index]
	if block == nil {
		if len(p.blocks) >= max(1, p.limit/32) {
			return protocolError("too many Converse blocks")
		}
		block = &contentBlock{}
		p.blocks[index] = block
	}
	delta := wire.Field(root, "delta")
	if delta.Kind() != oif.Object {
		return nil
	}
	call := wire.Field(delta, "toolUse")
	if !wire.Present(call) {
		return nil
	}
	if call.Kind() != oif.Object {
		return protocolError("expected response object")
	}
	part := wire.StringValue(wire.Field(call, "input"))
	if p.retained+len(part) > p.limit {
		return wire.ErrEventTooLarge
	}
	p.retained += len(part)
	block.args.WriteString(part)
	return nil
}

func bedrockHeader(message eventstream.Message, name string) string {
	if v := message.Headers.Get(name); v != nil {
		return v.String()
	}
	return ""
}

func bedrockStreamError(message eventstream.Message, limit int) *wire.UpstreamError {
	var code string
	switch bedrockHeader(message, ":message-type") {
	case "error":
		code = bedrockHeader(message, ":error-code")
	case "exception":
		code = bedrockHeader(message, ":exception-type")
	default:
		code = bedrockHeader(message, ":exception-type")
		if code == "" {
			code = bedrockHeader(message, ":error-code")
		}
	}
	msg := bedrockHeader(message, ":error-message")
	if msg == "" && len(message.Payload) > 0 {
		if doc, err := oif.ParseJSON(message.Payload, oif.Limits{MaxBytes: limit, AllowDuplicateKeys: true}); err == nil && doc.Root().Kind() == oif.Object {
			msg = wire.StringValue(wire.Field(doc.Root(), "message"))
			if msg == "" {
				msg = wire.StringValue(wire.Field(doc.Root(), "Message"))
			}
		}
	}
	if msg == "" {
		msg = "Bedrock stream failed"
	}
	return &wire.UpstreamError{Code: code, Message: msg}
}

func streamBedrockEvents(r io.Reader, limit int, route string, emit wire.Emit, emitDoc docEmitter, observe func(oif.Event) error, native bool) (*wire.Completion, error) {
	p := &bedrockStreamParser{c: &wire.Completion{ProviderModel: route}, limit: limit, blocks: map[int64]*contentBlock{}}
	decoder := eventstream.NewDecoder()
	var scratch oif.Parser
	needEvent := observe != nil
	sequence := uint64(0)
	for {
		message, rawFrame, e := awsframe.ReadEventWith(decoder, r, limit)
		if errors.Is(e, io.EOF) {
			if p.stopped {
				return p.c, nil
			}
			return p.c, &wire.ProtocolError{Detail: "Converse stream ended before messageStop", Truncated: true}
		}
		if e != nil {
			if errors.Is(e, wire.ErrEventTooLarge) {
				return p.c, e
			}
			if errors.Is(e, io.ErrUnexpectedEOF) {
				return p.c, &wire.ProtocolError{Detail: "truncated AWS event", Truncated: true}
			}
			return p.c, protocolError("invalid bounded AWS event stream")
		}
		if bedrockHeader(message, ":message-type") != "event" {
			return p.c, bedrockStreamError(message, limit)
		}
		kind := bedrockHeader(message, ":event-type")
		var doc oif.Document
		var event oif.Event
		if needEvent {
			event, e = openai.LiftEvent(wire.Bedrock, string(message.Payload), kind, sequence, limit)
			if e != nil {
				return p.c, e
			}
			doc = event.Source()
		} else {
			doc, e = scratch.ParseBytesView(message.Payload, oif.Limits{MaxBytes: limit, AllowDuplicateKeys: true}, false)
			if e != nil {
				return p.c, &wire.ProtocolError{Detail: e.Error()}
			}
		}
		sequence++
		root := doc.Root()
		var accountingErr error
		if kind == "metadata" && root.Kind() == oif.Object {
			var observed *wire.Usage
			observed, accountingErr = bedrockUsageValue(wire.Field(root, "usage"))
			if accountingErr == nil && observed != nil {
				p.c.Usage = observed
				p.c.UsageComplete = p.stopped
			}
		}
		if observe != nil {
			if e := observe(event); e != nil {
				return p.c, e
			}
		}
		if accountingErr != nil {
			return p.c, accountingErr
		}
		if root.Kind() != oif.Object {
			return p.c, protocolError("invalid AWS event payload")
		}
		if err := p.apply(kind, root); err != nil {
			return p.c, err
		}
		if emitDoc != nil {
			if e := emitDoc(doc, kind); e != nil {
				return p.c, e
			}
		} else if native {
			if e := emit(rawFrame); e != nil {
				return p.c, e
			}
		} else {
			f := doc.Fields()
			f["type"] = raw(kind)
			if e := emit(eventFrame(kind, f)); e != nil {
				return p.c, e
			}
		}
	}
}
