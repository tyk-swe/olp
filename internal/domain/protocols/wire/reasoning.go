package wire

import (
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

type OutputKind uint8

const (
	Answer OutputKind = iota
	Reasoning
	Function
)

type OutputPart struct {
	Kind OutputKind
	Text string
	Call int
}

func ChatReasoningText(message oif.Value) string {
	for _, name := range []string{"reasoning_content", "reasoning"} {
		if text, ok := FieldString(message, name); ok && text != "" {
			return text
		}
	}
	var text strings.Builder
	for _, item := range Field(message, "reasoning_details").Elements() {
		switch StringValue(Field(item, "type")) {
		case "reasoning.text":
			text.WriteString(StringValue(Field(item, "text")))
		case "reasoning.summary":
			text.WriteString(StringValue(Field(item, "summary")))
		}
	}
	return text.String()
}

type ReplayStatus uint8

const (
	NoReplay ReplayStatus = iota
	Replayable
	IncompleteReplay
)
