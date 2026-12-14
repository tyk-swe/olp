package protocols

import (
	"bytes"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

// ParseBedrockRequest retains the native Converse document. Its model and
// delivery mode belong to the URL, so neither is introduced into the payload.
func ParseBedrockRequest(body []byte, model string, stream bool) (*wire.Request, error) {
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one valid JSON object."}
	}
	doc, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil || doc.Root().Kind() != oif.Object {
		return nil, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one valid JSON object."}
	}
	if !ids.ValidRouteSlug(model) {
		return nil, &wire.RequestError{Code: "invalid_value", Param: "model", Message: "The model must name a published route."}
	}
	messages, ok := doc.Root().Lookup("messages")
	if !ok || messages.Kind() != oif.Array || len(messages.Elements()) == 0 {
		return nil, &wire.RequestError{Code: "invalid_value", Param: "messages", Message: "Converse requires a non-empty messages array."}
	}
	for _, message := range messages.Elements() {
		role, _ := message.Lookup("role")
		name, _ := role.Text()
		content, _ := message.Lookup("content")
		if name != "user" && name != "assistant" || content.Kind() != oif.Array || len(content.Elements()) == 0 {
			return nil, &wire.RequestError{Code: "invalid_value", Param: "messages", Message: "Converse messages require user or assistant roles and non-empty content."}
		}
	}
	return pathRequest(wire.Bedrock, model, stream, doc)
}
