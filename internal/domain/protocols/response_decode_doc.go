package protocols

import (
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func hasMultipleCandidates(encodedWire wire.Format, root oif.Value) bool {
	if root.Kind() != oif.Object {
		return true
	}
	v, ok := root.Lookup(candidateField(encodedWire))
	return ok && v.Kind() == oif.Array && v.Len() >= 2
}

func decodeAnthropicDoc(doc oif.Document, route string, target wire.Format) (*wire.Completion, error) {
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("message is not an object")
	}
	typ := wire.StringValue(wire.Field(root, "type"))
	if typ == "error" {
		if upstream := openai.ParseErrorBody(doc.Bytes()); upstream != nil {
			return nil, upstream
		}
		return nil, protocolError("invalid native error envelope")
	}
	if typ != "message" || wire.StringValue(wire.Field(root, "role")) != "assistant" {
		return nil, protocolError("invalid Anthropic message")
	}
	stop := wire.Field(root, "stop_reason")
	if wire.Present(stop) && stop.Kind() != oif.String {
		return nil, protocolError("invalid stop reason")
	}
	reason := wire.StringValue(stop)
	c := &wire.Completion{
		UpstreamID:    wire.StringValue(wire.Field(root, "id")),
		ProviderModel: wire.StringValue(wire.Field(root, "model")),
		FinishReason:  anthropicFinish(reason),
	}
	content := wire.Field(root, "content")
	if content.Kind() != oif.Array {
		return nil, protocolError("message content is not an array")
	}
	if err := decodeAssistant(c, wire.Anthropic, content); err != nil {
		return nil, err
	}
	var err error
	c.Usage, err = anthropicUsageValue(wire.Field(root, "usage"))
	if err != nil {
		return nil, err
	}
	if target == wire.Anthropic || target.Operation() != "generation" {
		if published, err := oif.ApplySorted(doc, []oif.Change{{Pointer: "/model", Value: wire.QuoteJSON(route), Origin: oif.IdentityBinding, Reason: "published response model"}}); err == nil {
			c.SetDocument(published)
		} else {
			c.SetBody(wire.SortedJSON(doc.Raw(), root, "model", wire.QuoteJSON(route), true, ""))
		}
	}
	return c, nil
}

func anthropicUsageValue(usageVal oif.Value) (*wire.Usage, error) {
	if !wire.Present(usageVal) {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	var st anthropicUsageState
	st.applyUsage(usageVal, false, false)
	return st.usage()
}

func decodeGeminiDoc(doc oif.Document, route string, target wire.Format, partial bool) (*wire.Completion, error) {
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("generation is not an object")
	}
	if wire.Present(wire.Field(root, "error")) {
		if upstream := openai.ParseErrorBody(doc.Bytes()); upstream != nil {
			return nil, upstream
		}
		return nil, protocolError("invalid native error envelope")
	}
	candidates := wire.Field(root, "candidates")
	candLen := 0
	if candidates.Kind() == oif.Array {
		candLen = candidates.Len()
	}
	hasPromptFeedback := wire.Present(wire.Field(root, "promptFeedback"))
	if candLen == 0 && !hasPromptFeedback && !partial {
		return nil, protocolError("generation has no candidates")
	}
	c := &wire.Completion{
		UpstreamID:    wire.StringValue(wire.Field(root, "responseId")),
		ProviderModel: wire.StringValue(wire.Field(root, "modelVersion")),
	}
	var seen map[int64]bool
	if candLen > 1 {
		seen = make(map[int64]bool, candLen)
	}
	for i := range candLen {
		dest := c
		if i > 0 {
			dest = &wire.Completion{}
		}
		if err := decodeGeminiCandidateValue(candidates.Elem(i), i, partial, seen, dest); err != nil {
			return nil, err
		}
	}
	if candLen == 0 && hasPromptFeedback {
		c.FinishReason = "content_filter"
	}
	var err error
	c.Usage, err = geminiUsageValue(wire.Field(root, "usageMetadata"))
	if err != nil {
		return nil, err
	}
	if !partial && c.Usage != nil {
		queries, err := geminiGroundingQueriesValue(candidates)
		if err != nil {
			return nil, err
		}
		c.Usage.ToolCalls = gemini.SearchToolCalls(queries)
	}
	if target == wire.Gemini || target == wire.GeminiStream || target.Operation() != "generation" {
		_, hasModel := root.Lookup("modelVersion")
		if hasModel {
			if published, err := oif.ApplySorted(doc, []oif.Change{{Pointer: "/modelVersion", Value: wire.QuoteJSON(route), Origin: oif.IdentityBinding, Reason: "published response model"}}); err == nil {
				c.SetDocument(published)
			} else {
				c.SetBody(wire.SortedJSON(doc.Raw(), root, "modelVersion", wire.QuoteJSON(route), false, ""))
			}
		} else {
			if published, err := oif.ApplySorted(doc, nil); err == nil {
				c.SetDocument(published)
			} else {
				c.SetBody(wire.SortedJSON(doc.Raw(), root, "", "", false, ""))
			}
		}
	}
	return c, nil
}

func decodeGeminiCandidateValue(candidate oif.Value, i int, partial bool, seen map[int64]bool, c *wire.Completion) error {
	if candidate.Kind() != oif.Object {
		return protocolError("invalid candidate")
	}
	idxVal := wire.Field(candidate, "index")
	idx, ok := wire.Count(idxVal)
	if !ok {
		if wire.Present(idxVal) {
			return protocolError("invalid candidate index")
		}
		idx = int64(i)
	}
	if seen != nil {
		if seen[idx] {
			return protocolError("duplicate candidate index")
		}
		seen[idx] = true
	}
	finish := wire.Field(candidate, "finishReason")
	if wire.Present(finish) && finish.Kind() != oif.String {
		return protocolError("invalid finish reason")
	}
	reason := wire.StringValue(finish)
	content := wire.Field(candidate, "content")
	if wire.Present(content) {
		if content.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		parts := wire.Field(content, "parts")
		if parts.Kind() == oif.Array {
			if err := decodeAssistant(c, wire.Gemini, parts); err != nil {
				return err
			}
		}
	}
	if !partial || reason != "" {
		c.FinishReason = geminiFinish(reason)
		if c.FinishReason == "stop" && len(c.ToolCalls) > 0 {
			c.FinishReason = "tool_calls"
		}
	}
	return nil
}

func decodeBedrockDoc(doc oif.Document, route string) (*wire.Completion, error) {
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("invalid Converse result")
	}
	output := wire.Field(root, "output")
	if output.Kind() != oif.Object {
		return nil, protocolError("missing Converse output")
	}
	message := wire.Field(output, "message")
	if message.Kind() != oif.Object || wire.StringValue(wire.Field(message, "role")) != "assistant" {
		return nil, protocolError("invalid Converse message")
	}
	stopReason := wire.StringValue(wire.Field(root, "stopReason"))
	if stopReason == "" {
		return nil, protocolError("missing Converse stop reason")
	}
	c := &wire.Completion{ProviderModel: route, FinishReason: bedrockFinish(stopReason)}
	content := wire.Field(message, "content")
	if err := decodeAssistant(c, wire.Bedrock, content); err != nil {
		return nil, err
	}
	var err error
	c.Usage, err = bedrockUsageValue(wire.Field(root, "usage"))
	return c, err
}
