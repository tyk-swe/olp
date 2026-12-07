package protocols

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// ReadBedrockEvent checks the advertised length before the maintained AWS
// decoder allocates headers or payload, and lets that decoder verify both CRCs.
func ReadBedrockEvent(r io.Reader, limit int) (eventstream.Message, error) {
	msg, _, err := readBedrockEventWith(eventstream.NewDecoder(), r, limit)
	return msg, err
}

func readBedrockEventWith(decoder *eventstream.Decoder, r io.Reader, limit int) (eventstream.Message, []byte, error) {
	var prelude [12]byte
	if _, e := io.ReadFull(r, prelude[:]); e != nil {
		return eventstream.Message{}, nil, e
	}
	size := binary.BigEndian.Uint32(prelude[:4])
	if size > uint32(limit) {
		return eventstream.Message{}, nil, wire.ErrEventTooLarge
	}
	if size < 16 {
		return eventstream.Message{}, nil, protocolError("invalid AWS event length")
	}
	headerBytes := binary.BigEndian.Uint32(prelude[4:8])
	if headerBytes > size-16 {
		return eventstream.Message{}, nil, protocolError("invalid AWS header length")
	}
	frame := make([]byte, int(size))
	copy(frame, prelude[:])
	if _, err := io.ReadFull(r, frame[12:]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return eventstream.Message{}, nil, err
	}
	if err := awsframe.ValidateHeaders(frame[12 : 12+headerBytes]); err != nil {
		return eventstream.Message{}, nil, err
	}
	msg, err := decoder.Decode(bytes.NewReader(frame), nil)
	return msg, frame, err
}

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
		if block.args.Len() != 0 {
			if _, e := object([]byte(block.args.String())); e != nil {
				return protocolError("incomplete Converse tool arguments")
			}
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
	case "metadata":
		if !p.stopped {
			return protocolError("Converse metadata before stop")
		}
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

func streamBedrockEvents(r io.Reader, limit int, route string, emit wire.Emit, emitDoc docEmitter, observe func(oif.Event) error, native bool) (*wire.Completion, error) {
	p := &bedrockStreamParser{c: &wire.Completion{ProviderModel: route}, limit: limit, blocks: map[int64]*contentBlock{}}
	decoder := eventstream.NewDecoder()
	var scratch oif.Parser
	needEvent := observe != nil
	sequence := uint64(0)
	for {
		message, rawFrame, e := readBedrockEventWith(decoder, r, limit)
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
			return p.c, &wire.UpstreamError{Code: bedrockHeader(message, ":exception-type"), Message: "Bedrock stream failed"}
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
			doc, e = scratch.ParseBytesView(message.Payload, oif.Limits{MaxBytes: limit}, false)
			if e != nil {
				return p.c, &wire.ProtocolError{Detail: e.Error()}
			}
		}
		sequence++
		root := doc.Root()
		var accountingErr error
		if kind == "metadata" && p.stopped && root.Kind() == oif.Object {
			var observed *wire.Usage
			observed, accountingErr = bedrockUsageValue(wire.Field(root, "usage"))
			if accountingErr == nil {
				p.c.Usage = observed
				p.c.UsageComplete = observed != nil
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
