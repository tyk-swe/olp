package protocols

import (
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type responseSummaryKey struct {
	output  int
	index   int
	content bool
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
	out = wire.AppendJSONString(out, text)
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

func (t *streamTranslator) responseReasoningDelta(key responseSummaryKey, text string) error {
	if text == "" || !t.showReasoning {
		return nil
	}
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

func (t *streamTranslator) responseReasoningSnapshot(key responseSummaryKey, text string) error {
	if text == "" || !t.showReasoning {
		return nil
	}
	buffer := t.responseReasoning[key]
	if buffer == nil {
		return t.responseReasoningDelta(key, text)
	}
	current := buffer.String()
	if !strings.HasPrefix(text, current) {
		return protocolError("Responses reasoning snapshot disagrees with streamed deltas")
	}
	return t.responseReasoningDelta(key, text[len(current):])
}

func responseReasoningIndexes(root oif.Value, indexField string) (int, int) {
	outputIndex, _ := wire.Position(wire.Field(root, "output_index"))
	index, _ := wire.Position(wire.Field(root, indexField))
	return outputIndex, index
}

func responseSummaryIndexes(root oif.Value) (int, int) {
	return responseReasoningIndexes(root, "summary_index")
}

func (t *streamTranslator) responseReasoningItemSnapshot(outputIndex int, item oif.Value) error {
	if wire.StringValue(wire.Field(item, "type")) != "reasoning" {
		return nil
	}
	summary := wire.Field(item, "summary")
	for summaryIndex := range summary.Len() {
		part := summary.Elem(summaryIndex)
		if wire.StringValue(wire.Field(part, "type")) != "summary_text" {
			continue
		}
		key := responseSummaryKey{output: outputIndex, index: summaryIndex}
		if err := t.responseReasoningSnapshot(key, wire.StringValue(wire.Field(part, "text"))); err != nil {
			return err
		}
	}
	content := wire.Field(item, "content")
	for contentIndex := range content.Len() {
		part := content.Elem(contentIndex)
		if wire.StringValue(wire.Field(part, "type")) != "reasoning_text" {
			continue
		}
		key := responseSummaryKey{output: outputIndex, index: contentIndex, content: true}
		if err := t.responseReasoningSnapshot(key, wire.StringValue(wire.Field(part, "text"))); err != nil {
			return err
		}
	}
	return nil
}

func validResponsesSummaryPart(part oif.Value) bool {
	return validResponsesReasoningPart(part, "summary_text")
}

func validResponsesReasoningTextPart(part oif.Value) bool {
	return validResponsesReasoningPart(part, "reasoning_text")
}

func validResponsesReasoningPart(part oif.Value, kind string) bool {
	if part.Kind() != oif.Object || wire.StringValue(wire.Field(part, "type")) != kind {
		return false
	}
	text := wire.Field(part, "text")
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
