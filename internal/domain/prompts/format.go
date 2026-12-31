package prompts

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/ptr"
)

type RenderFormat string

const (
	FormatCanonical RenderFormat = "canonical"
	FormatOpenAI    RenderFormat = "openai"
	FormatAnthropic RenderFormat = "anthropic"
)

func ParseRenderFormat(raw string) (RenderFormat, bool) {
	switch RenderFormat(raw) {
	case "", FormatCanonical:
		return FormatCanonical, true
	case FormatOpenAI:
		return FormatOpenAI, true
	case FormatAnthropic:
		return FormatAnthropic, true
	default:
		return "", false
	}
}

// SplitLeadingSystem lifts a leading system or developer message from a
// rendered prompt conversation, matching gateway wire-format expansion.
func SplitLeadingSystem(messages []Message) (string, bool, []Message) {
	if len(messages) == 0 || (messages[0].Role != "system" && messages[0].Role != "developer") {
		return "", false, messages
	}
	return messages[0].Content, true, messages[1:]
}

// FormattedParameter represents a single wire-format parameter name and its
// JSON-ready numeric string representation.
type FormattedParameter struct {
	Name  string
	Value string
}

// FormatParameters maps canonical prompt default parameters to target
// wire-format field names and JSON numeric representations.
func FormatParameters(parameters *Parameters, maxTokensField, topPField string) []FormattedParameter {
	if parameters == nil {
		return nil
	}
	var out []FormattedParameter
	if parameters.Temperature != nil {
		out = append(out, FormattedParameter{
			Name:  "temperature",
			Value: strconv.FormatFloat(*parameters.Temperature, 'g', -1, 64),
		})
	}
	if parameters.TopP != nil {
		out = append(out, FormattedParameter{
			Name:  topPField,
			Value: strconv.FormatFloat(*parameters.TopP, 'g', -1, 64),
		})
	}
	if parameters.MaxOutputTokens != nil {
		out = append(out, FormattedParameter{
			Name:  maxTokensField,
			Value: strconv.FormatInt(*parameters.MaxOutputTokens, 10),
		})
	}
	return out
}

// ShapedPrompt holds rendered prompt messages and parameters shaped for a
// specific render format (canonical, openai, or anthropic).
type ShapedPrompt struct {
	System            *string
	Messages          []Message
	DefaultParameters *Parameters
	Temperature       *float64
	TopP              *float64
	MaxTokens         *int64
}

// ShapeRendered formats rendered prompt messages and default parameters for the
// requested RenderFormat.
func ShapeRendered(format RenderFormat, rendered []Message, parameters *Parameters) (ShapedPrompt, error) {
	switch format {
	case "", FormatCanonical:
		msgs := slices.Clone(rendered)
		if msgs == nil {
			msgs = []Message{}
		}
		return ShapedPrompt{
			Messages:          msgs,
			DefaultParameters: cloneParameters(parameters),
		}, nil
	case FormatOpenAI:
		msgs := slices.Clone(rendered)
		if msgs == nil {
			msgs = []Message{}
		}
		shaped := ShapedPrompt{Messages: msgs}
		if parameters != nil {
			shaped.Temperature = ptr.Clone(parameters.Temperature)
			shaped.TopP = ptr.Clone(parameters.TopP)
			shaped.MaxTokens = ptr.Clone(parameters.MaxOutputTokens)
		}
		return shaped, nil
	case FormatAnthropic:
		system, hasSystem, rest := SplitLeadingSystem(rendered)
		msgs := slices.Clone(rest)
		if msgs == nil {
			msgs = []Message{}
		}
		shaped := ShapedPrompt{Messages: msgs}
		if hasSystem {
			shaped.System = &system
		}
		if parameters != nil {
			shaped.Temperature = ptr.Clone(parameters.Temperature)
			shaped.TopP = ptr.Clone(parameters.TopP)
			shaped.MaxTokens = ptr.Clone(parameters.MaxOutputTokens)
		}
		return shaped, nil
	default:
		return ShapedPrompt{}, fmt.Errorf("unsupported render format %q", format)
	}
}
