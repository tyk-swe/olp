package protocols

import (
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type geminiStreamState struct {
	c                  *wire.Completion
	finished           map[int64]bool
	limit              int
	expectedCandidates int64
	primaryIndex       int64
	native             bool
	hasTools           bool
	seen               bool
	blocked            bool
	usageAtFinish      bool
	groundedQueries    int64
}

func (st *geminiStreamState) apply(root oif.Value) error {
	if root.Kind() != oif.Object {
		return protocolError("generation is not an object")
	}
	if wire.Present(wire.Field(root, "error")) {
		if upstream := openai.ParseErrorBody([]byte(root.Raw())); upstream != nil {
			return upstream
		}
		return protocolError("invalid native error envelope")
	}
	candidates := wire.Field(root, "candidates")
	if wire.Present(candidates) && candidates.Kind() != oif.Array {
		return protocolError("invalid candidate")
	}
	if st.c.UpstreamID == "" {
		st.c.UpstreamID = strings.Clone(wire.StringValue(wire.Field(root, "responseId")))
	}
	if st.c.ProviderModel == "" {
		st.c.ProviderModel = strings.Clone(wire.StringValue(wire.Field(root, "modelVersion")))
	}
	chunkFinish, err := st.applyCandidates(candidates)
	if err != nil {
		return err
	}
	grounded, err := geminiGroundingQueriesValue(candidates)
	if err != nil {
		return err
	}
	st.groundedQueries += grounded
	if candidates.Len() == 0 && wire.Present(wire.Field(root, "promptFeedback")) {
		chunkFinish = "content_filter"
		st.seen = true
		st.blocked = true
		st.finished[0] = true
	}
	if chunkFinish != "" {
		st.c.FinishReason = chunkFinish
		if st.c.FinishReason == "stop" && st.hasTools {
			st.c.FinishReason = "tool_calls"
		}
	}
	return st.applyUsage(root)
}

func (st *geminiStreamState) applyCandidates(candidates oif.Value) (string, error) {
	var chunkSeen map[int64]bool
	firstIdx := int64(-1)
	var chunkFinish string
	for i := range candidates.Len() {
		candidate := candidates.Elem(i)
		if candidate.Kind() != oif.Object {
			return "", protocolError("invalid candidate")
		}
		idxVal := wire.Field(candidate, "index")
		index, ok := wire.Count(idxVal)
		if !ok {
			if wire.Present(idxVal) {
				return "", protocolError("invalid candidate index")
			}
			index = int64(i)
		}
		if candidates.Len() == 1 {
			firstIdx = index
		} else {
			if chunkSeen == nil {
				chunkSeen = make(map[int64]bool, candidates.Len())
				if firstIdx >= 0 {
					chunkSeen[firstIdx] = true
				}
			}
			if chunkSeen[index] {
				return "", protocolError("duplicate candidate index")
			}
			chunkSeen[index] = true
		}
		if len(st.finished) >= max(1, st.limit/16) {
			if _, exists := st.finished[index]; !exists {
				return "", protocolError("too many streamed candidates")
			}
		}
		if st.finished[index] {
			if geminiCandidateHasOutput(candidate) {
				return "", protocolError("candidate continued after finish")
			}
			continue
		}
		if _, exists := st.finished[index]; !exists && st.expectedCandidates > 0 && int64(len(st.finished)) >= st.expectedCandidates {
			return "", protocolError("more candidates than the dispatched request")
		}
		if !st.seen {
			st.primaryIndex = index
		}
		primary := index == st.primaryIndex
		candTools, err := validateGeminiCandidateContent(candidate, primary, st.native)
		if err != nil {
			return "", err
		}
		if candTools {
			st.hasTools = true
		}
		st.usageAtFinish, st.c.UsageComplete = false, false
		reason := wire.StringValue(wire.Field(candidate, "finishReason"))
		st.finished[index] = reason != ""
		if primary && reason != "" {
			chunkFinish = geminiFinish(reason)
		}
		st.seen = true
	}
	return chunkFinish, nil
}

func (st *geminiStreamState) applyUsage(root oif.Value) error {
	usageVal := wire.Field(root, "usageMetadata")
	usage, err := geminiUsageValue(usageVal)
	if err != nil {
		return err
	}
	if wire.Present(usageVal) && usage != nil {
		st.c.Usage = usage
		allDone := st.seen
		for _, done := range st.finished {
			allDone = allDone && done
		}
		st.usageAtFinish = allDone
		st.c.UsageComplete = allDone && (st.blocked || st.expectedCandidates > 0 && int64(len(st.finished)) == st.expectedCandidates)
	}
	return nil
}

func geminiCandidateHasOutput(candidate oif.Value) bool {
	content := wire.Field(candidate, "content")
	if !wire.Present(content) || content.Kind() != oif.Object {
		return false
	}
	parts := wire.Field(content, "parts")
	for j := range parts.Len() {
		p := parts.Elem(j)
		if p.Kind() != oif.Object {
			continue
		}
		if wire.StringValue(wire.Field(p, "text")) != "" || wire.Present(wire.Field(p, "functionCall")) {
			return true
		}
	}
	return false
}

func validateGeminiCandidateContent(candidate oif.Value, first, native bool) (bool, error) {
	content := wire.Field(candidate, "content")
	if !wire.Present(content) {
		return false, nil
	}
	if content.Kind() != oif.Object {
		return false, protocolError("expected response object")
	}
	parts := wire.Field(content, "parts")
	hasTools := false
	for j := range parts.Len() {
		p := parts.Elem(j)
		if p.Kind() != oif.Object {
			return false, protocolError("invalid candidate part")
		}
		if textVal := wire.Field(p, "text"); wire.Present(textVal) && textVal.Kind() != oif.String {
			return false, protocolError("invalid candidate text")
		}
		if call := wire.Field(p, "functionCall"); wire.Present(call) {
			if call.Kind() != oif.Object {
				return false, protocolError("invalid function call")
			}
			hasPartial := wire.Present(wire.Field(call, "partialArgs")) || wire.Present(wire.Field(call, "willContinue"))
			if hasPartial && !native {
				return false, protocolError("partial function arguments are unsupported")
			}
			if wire.StringValue(wire.Field(call, "name")) == "" && (!native || !hasPartial) {
				return false, protocolError("function call has no name")
			}
			if args := wire.Field(call, "args"); wire.Present(args) && args.Kind() != oif.Object {
				return false, protocolError("invalid function arguments")
			}
			if first {
				hasTools = true
			}
		}
	}
	return hasTools, nil
}

func streamGeminiEvents(r io.Reader, limit int, route string, emit wire.Emit, emitDoc docEmitter, observe func(oif.Event) error, expectedCandidates int64) (*wire.Completion, error) {
	st := &geminiStreamState{
		c: &wire.Completion{}, finished: map[int64]bool{},
		limit: limit, expectedCandidates: expectedCandidates, native: emitDoc == nil,
	}
	quotedRoute := wire.QuoteJSON(route)
	defer func() {
		if st.c.Usage != nil {
			st.c.Usage.ToolCalls = gemini.SearchToolCalls(st.groundedQueries)
		}
	}()
	var scratch oif.Parser
	needEvent := observe != nil
	sequence := uint64(0)
	err := sse.Decode(r, limit, func(frame sse.Frame) (parsed error) {
		doc, event, e := openai.ParseStreamFrame(&scratch, wire.Gemini, frame, sequence, limit, needEvent)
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
		if err := st.apply(root); err != nil {
			return err
		}
		if emitDoc != nil {
			emitNow = true
		} else {
			encoded = emitSortedObjectSSE("", doc.Raw(), root, "modelVersion", quotedRoute, false)
		}
		return nil
	})
	if err != nil {
		return st.c, streamError(err)
	}
	if !st.seen {
		return st.c, &wire.ProtocolError{Detail: "empty Gemini stream", Truncated: true}
	}
	if !st.blocked && expectedCandidates > 0 && int64(len(st.finished)) != expectedCandidates {
		return st.c, &wire.ProtocolError{Detail: "stream ended before all requested candidates", Truncated: true}
	}
	for _, done := range st.finished {
		if !done {
			return st.c, &wire.ProtocolError{Detail: "stream ended before candidate finish", Truncated: true}
		}
	}
	st.c.UsageComplete = st.c.Usage != nil && st.usageAtFinish
	return st.c, nil
}
