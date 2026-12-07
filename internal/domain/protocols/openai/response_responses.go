package openai

import (
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func DecodeResponse(body []byte, route string) (*wire.Completion, error) {
	return decodeResponse(body, route, false)
}

func DecodeBackgroundResponse(body []byte, route string) (*wire.Completion, error) {
	return decodeResponse(body, route, true)
}

func decodeResponse(body []byte, route string, background bool) (*wire.Completion, error) {
	source, err := liftResult(wire.Responses, body)
	if err != nil {
		return nil, err
	}
	doc := source.Source()
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, &wire.ProtocolError{Detail: "response is not a JSON object"}
	}
	status, _ := wire.FieldString(root, "status")
	pending := background && (status == "queued" || status == "in_progress")
	if !pending {
		if err := terminalResponseErrorValue(root); err != nil {
			return nil, err
		}
	} else if errVal, present := root.Lookup("error"); present && errVal.Kind() != oif.Null {
		return nil, &wire.ProtocolError{Detail: "pending response contains an error"}
	}
	usageVal, _ := root.Lookup("usage")
	usage, err := responseUsageValue(usageVal)
	if err != nil {
		return nil, err
	}
	c, err := responseSummaryValue(root, usage, true)
	if err != nil {
		return nil, err
	}
	c.UsageComplete = !pending && c.Usage != nil
	c.Native = source
	if pending {
		c.Native, _ = oif.NewResult(source.Descriptor(), doc, oif.Pending)
	}
	c.Body = wire.SortedJSON(doc.Raw(), root, "model", wire.QuoteJSON(route), true, "")
	return c, nil
}

func terminalResponseErrorValue(root oif.Value) error {
	if errVal, present := root.Lookup("error"); present && errVal.Kind() != oif.Null {
		if upstream := errorObjectValue(errVal); upstream != nil {
			return upstream
		}
		return &wire.ProtocolError{Detail: "response has an invalid error object"}
	}
	if _, present := root.Lookup("status"); !present {
		return nil
	}
	status, _ := wire.FieldString(root, "status")
	switch status {
	case "completed", "incomplete":
		return nil
	case "failed":
		return &wire.UpstreamError{Message: "upstream reported a failed response"}
	default:
		return &wire.ProtocolError{Detail: "response is not terminal"}
	}
}

func responseSummaryValue(root oif.Value, usage *wire.Usage, collect bool) (*wire.Completion, error) {
	if kind, ok := wire.FieldString(root, "object"); ok && kind != "response" {
		return nil, &wire.ProtocolError{Detail: "unexpected object " + kind}
	}
	output, present := root.Lookup("output")
	if !present || output.Kind() != oif.Array {
		return nil, &wire.ProtocolError{Detail: "response has no output array"}
	}
	c := &wire.Completion{Usage: usage}
	if id, ok := wire.FieldString(root, "id"); ok {
		c.UpstreamID = strings.Clone(id)
	}
	if model, ok := wire.FieldString(root, "model"); ok {
		c.ProviderModel = strings.Clone(model)
	}
	hasToolCalls, err := collectResponseOutput(output, c, collect)
	if err != nil {
		return nil, err
	}
	if usage != nil {
		usage.ToolCalls = responseToolCallsDocument(output)
	}
	c.FinishReason = responseFinishReason(root, hasToolCalls)
	return c, nil
}

func collectResponseOutput(output oif.Value, c *wire.Completion, collect bool) (bool, error) {
	var text, reasoning strings.Builder
	hasToolCalls := false
	for i := range output.Len() {
		item := output.Elem(i)
		if item.Kind() != oif.Object {
			return false, &wire.ProtocolError{Detail: "output item is not an object"}
		}
		kind, _ := wire.FieldString(item, "type")
		switch kind {
		case "message":
			if collect {
				collectResponseMessage(item, c, &text)
			}
		case "reasoning":
			if collect {
				collectResponseReasoning(item, &reasoning)
			}
		case "function_call":
			hasToolCalls = true
			if collect {
				c.ToolCalls = append(c.ToolCalls, decodeResponseToolCall(item))
			}
		}
	}
	if collect {
		c.OutputText = text.String()
		c.ReasoningText = reasoning.String()
	}
	return hasToolCalls, nil
}

func collectResponseMessage(item oif.Value, c *wire.Completion, text *strings.Builder) {
	parts, _ := item.Lookup("content")
	for j := range parts.Len() {
		part := parts.Elem(j)
		if part.Kind() != oif.Object {
			continue
		}
		switch partKind, _ := wire.FieldString(part, "type"); partKind {
		case "output_text":
			value, _ := wire.FieldString(part, "text")
			text.WriteString(value)
		case "refusal":
			if refusal, ok := wire.FieldString(part, "refusal"); ok {
				c.Refusal = strings.Clone(refusal)
			}
		}
	}
}

func collectResponseReasoning(item oif.Value, reasoning *strings.Builder) {
	collectReasoningParts(wire.Field(item, "summary"), "summary_text", reasoning)
	collectReasoningParts(wire.Field(item, "content"), "reasoning_text", reasoning)
}

func collectReasoningParts(parts oif.Value, kind string, reasoning *strings.Builder) {
	for j := range parts.Len() {
		part := parts.Elem(j)
		if part.Kind() != oif.Object {
			continue
		}
		if partKind, _ := wire.FieldString(part, "type"); partKind == kind {
			reasoning.WriteString(wire.StringValue(wire.Field(part, "text")))
		}
	}
}

func decodeResponseToolCall(item oif.Value) wire.ToolCall {
	var tc wire.ToolCall
	if v, ok := wire.FieldString(item, "call_id"); ok {
		tc.ID = strings.Clone(v)
	}
	if v, ok := wire.FieldString(item, "name"); ok {
		tc.Name = strings.Clone(v)
	}
	if v, ok := wire.FieldString(item, "arguments"); ok {
		tc.Arguments = strings.Clone(v)
	}
	return tc
}

func responseFinishReason(root oif.Value, hasToolCalls bool) string {
	status, _ := wire.FieldString(root, "status")
	switch {
	case status == "incomplete":
		if details, present := root.Lookup("incomplete_details"); present && details.Kind() == oif.Object {
			if reason, ok := wire.FieldString(details, "reason"); ok && reason == "content_filter" {
				return "content_filter"
			}
		}
		return "length"
	case hasToolCalls:
		return "tool_calls"
	case status == "completed" || status == "":
		return "stop"
	default:
		return strings.Clone(status)
	}
}

func responseToolCallsDocument(output oif.Value) map[string]int64 {
	var calls map[string]int64
	for i := range output.Len() {
		item := output.Elem(i)
		kind, ok := item.Lookup("type")
		if !ok || kind.Kind() != oif.String {
			continue
		}
		name, ok := kind.Chars()
		if !ok || name != "web_search_call" && name != "file_search_call" {
			continue
		}
		status, ok := item.Lookup("status")
		if !ok || status.Kind() != oif.String {
			continue
		}
		done, ok := status.Chars()
		if !ok || done != "completed" {
			continue
		}
		if calls == nil {
			calls = map[string]int64{}
		}
		switch name {
		case "web_search_call":
			calls["web_search"]++
		case "file_search_call":
			calls["file_search"]++
		}
	}
	return calls
}
