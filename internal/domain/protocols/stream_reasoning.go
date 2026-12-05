package protocols

import (
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/jsonshape"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type responseSummaryKey struct {
	output  int
	summary int
}

func (t *streamTranslator) reasoningDelta(text string) error {
	if text == "" || !t.showReasoning {
		return nil
	}
	if e := t.start(""); e != nil {
		return e
	}
	if t.collectReasoning {
		if e := t.reserve(len(text)); e != nil {
			return e
		}
		t.reasoning.WriteString(text)
	}
	switch t.target {
	case wire.Chat:
		return t.emitChatDeltaString("reasoning_content", text)
	case wire.Gemini, wire.GeminiStream:
		return t.emitGeminiTextDelta(text, true)
	}
	return nil
}

func (t *streamTranslator) emitGeminiTextDelta(text string, thought bool) error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+len(text)+148)
	out = append(out, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":"...)
	out = jsonshape.AppendJSONString(out, text)
	if thought {
		out = append(out, ",\"thought\":true"...)
	}
	out = append(out, "}],\"role\":\"model\"},\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	out = append(out, "}],\"modelVersion\":"...)
	out = append(out, t.quotedRoute...)
	out = append(out, ",\"responseId\":"...)
	out = append(out, t.quotedID...)
	out = append(out, "}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) responseReasoningDelta(outputIndex, summaryIndex int, text string) error {
	if text == "" || !t.showReasoning {
		return nil
	}
	key := responseSummaryKey{output: outputIndex, summary: summaryIndex}
	if t.responseReasoning == nil {
		t.responseReasoning = map[responseSummaryKey]*strings.Builder{}
	}
	buffer := t.responseReasoning[key]
	if buffer == nil {
		if err := t.reserve(16); err != nil {
			return err
		}
		buffer = &strings.Builder{}
		t.responseReasoning[key] = buffer
	}
	if err := t.reserve(len(text)); err != nil {
		return err
	}
	buffer.WriteString(text)
	return t.reasoningDelta(text)
}

func (t *streamTranslator) responseReasoningSnapshot(outputIndex, summaryIndex int, text string) error {
	if text == "" || !t.showReasoning {
		return nil
	}
	key := responseSummaryKey{output: outputIndex, summary: summaryIndex}
	buffer := t.responseReasoning[key]
	if buffer == nil {
		return t.responseReasoningDelta(outputIndex, summaryIndex, text)
	}
	current := buffer.String()
	if !strings.HasPrefix(text, current) {
		return protocolError("Responses reasoning summary snapshot disagrees with streamed deltas")
	}
	return t.responseReasoningDelta(outputIndex, summaryIndex, text[len(current):])
}

func responseSummaryIndexes(root oif.Value) (int, int) {
	outputIndex, _ := valuePosition(field(root, "output_index"))
	summaryIndex, _ := valuePosition(field(root, "summary_index"))
	return outputIndex, summaryIndex
}

func (t *streamTranslator) responseReasoningItemSnapshot(outputIndex int, item oif.Value) error {
	if valueStr(field(item, "type")) != "reasoning" {
		return nil
	}
	summary := field(item, "summary")
	for summaryIndex := range summary.Len() {
		part := summary.Elem(summaryIndex)
		if valueStr(field(part, "type")) != "summary_text" {
			continue
		}
		if err := t.responseReasoningSnapshot(outputIndex, summaryIndex, valueStr(field(part, "text"))); err != nil {
			return err
		}
	}
	return nil
}

func validResponsesSummaryPart(part oif.Value) bool {
	if part.Kind() != oif.Object || valueStr(field(part, "type")) != "summary_text" {
		return false
	}
	text := field(part, "text")
	if text.Kind() != oif.String {
		return false
	}
	for i := range part.Len() {
		name := part.MemberAt(i).Name
		if name != "type" && name != "text" {
			return false
		}
	}
	return true
}
