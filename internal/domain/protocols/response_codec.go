package protocols

import (
	"io"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type ResponseCodec struct {
	native        *wire.Request
	caller        *wire.Request
	route         string
	encoding      string
	candidates    int64
	showReasoning bool
	replay        ReasoningReplay
}

func PrepareResponse(native, caller *wire.Request, route, encoding string) ResponseCodec {
	candidates, path := int64(0), ""
	switch native.Family {
	case wire.Gemini:
		candidates, path = 1, "/generationConfig/candidateCount"
	case wire.Chat, wire.Completions:
		path = "/n"
	}
	if value, ok := native.OIF().Document().Lookup(path); path != "" && ok {
		if count, valid := count(value.Bytes()); valid && count > 0 {
			candidates = count
		}
	}
	return ResponseCodec{native: native, caller: caller, route: route, encoding: encoding, candidates: candidates, showReasoning: ReasoningVisibility(caller.Family, caller)}
}

func (c ResponseCodec) WithReplay(replay ReasoningReplay) ResponseCodec {
	result := c
	result.replay = replay
	return result
}

func (c ResponseCodec) Native(body []byte) (*wire.Completion, error) {
	return c.decode(body, c.native.Family)
}

func (c ResponseCodec) Project(body []byte) (*wire.Completion, error) {
	return c.decode(body, c.caller.Family)
}

func (c ResponseCodec) ProjectDecoded(body []byte, native *wire.Completion) (*wire.Completion, error) {
	if native == nil {
		return c.Project(body)
	}
	if c.native.Family == c.caller.Family {
		return native, nil
	}
	if c.native.Family == wire.Chat && c.caller.Family == wire.Completions {
		return c.Project(body)
	}
	if native.Native.Outcome() == oif.Pending {
		return c.Project(body)
	}
	if c.caller.Family.Operation() == "generation" && native.Native.Source().Valid() {
		if c.native.Family == wire.Responses && c.caller.Family != wire.Responses {
			if err := validateResponsesOutputValue(native.Native.Source().Root()); err != nil {
				return nil, err
			}
		}
		out := *native
		return projectDecodedCompletion(c.native.Family, c.caller.Family, native.Native.Source(), body, c.route, &out, c.caller, c.showReasoning, c.replay)
	}
	return c.Project(body)
}

func (c ResponseCodec) decode(body []byte, target wire.Format) (*wire.Completion, error) {
	request := c.native
	if target == wire.Responses && c.caller.Family == target {
		request = c.caller
	}
	if c.caller.Family == wire.Rerank && c.caller.Field("return_documents") != nil {
		withProjection, err := request.WithField("return_documents", raw(rerankReturnDocuments(c.caller)))
		if err != nil {
			return nil, err
		}
		request = withProjection
	}
	return decode(c.native.Family, target, body, c.route, c.encoding, request, c.showReasoning, c.replay)
}

func (c ResponseCodec) Stream(reader io.Reader, maxEvent int, emit wire.Emit, observe func(oif.Event) error) (*wire.Completion, error) {
	return streamWithEventsReasoning(c.native.Family, c.caller.Family, reader, maxEvent, c.route, c.caller.IncludeUsage, emit, observe, streamProjection{caller: c.caller, visible: c.showReasoning, replay: c.replay}, c.candidates)
}

func (c ResponseCodec) StreamNative(reader io.Reader, maxEvent int, emit wire.Emit, observe func(oif.Event) error) (*wire.Completion, error) {
	return StreamWithEvents(c.native.Family, c.native.Family, reader, maxEvent, c.route, true, emit, observe, c.candidates)
}

func (c ResponseCodec) Aggregate(reader io.Reader, maxEvent int, observe func(oif.Event) error) (*wire.Completion, error) {
	return streamWithEventsReasoning(c.native.Family, c.caller.Family, reader, maxEvent, c.route, c.caller.IncludeUsage, func([]byte) error { return nil }, observe, streamProjection{caller: c.caller, visible: c.showReasoning, replay: c.replay, aggregate: true}, c.candidates)
}
