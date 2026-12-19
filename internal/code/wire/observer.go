package wire

import (
	"net/http"
	"strconv"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// Observer reads one generation's upstream response from copies of its
// bytes. Event takes each SSE event's data and Unary a whole body; Finish
// reports the outcome a stream implied without its final event.
type Observer interface {
	Event(data []byte) code.Observation
	Unary(body []byte) code.Observation
	Finish() (code.Observation, bool)
}

// ClassifyMessages reads an Anthropic Messages request.
func ClassifyMessages(body []byte, headers http.Header) (code.Request, error) {
	return classify(body, headers, string(code.ProtocolMessages), "max_tokens")
}

// ClassifyChat reads a Chat Completions request.
func ClassifyChat(body []byte, headers http.Header) (code.Request, error) {
	return classify(body, headers, string(code.ProtocolChat), "max_completion_tokens", "max_tokens")
}

func classify(body []byte, headers http.Header, operation string, caps ...string) (code.Request, error) {
	var request code.Request
	document, err := oif.ParseJSON(body, oif.Limits{MaxBytes: max(MaxBody, len(body))})
	if err != nil || document.Root().Kind() != oif.Object {
		return request, code.Refuse(400, "code_body_invalid")
	}
	root := document.Root()
	model, ok := field(root, "model").Text()
	if !ok || code.ValidateModels([]string{model}) != nil {
		return request, code.Refuse(400, "code_model_invalid")
	}
	identity, err := RequestIdentity(headers, root)
	if err != nil {
		return request, err
	}
	request.Operation = code.Operation{Name: operation, Model: model, Identity: identity}
	if operation == string(code.ProtocolChat) {
		request.ChatChoices = 1
		if choices, ok := wire.FieldCount(root, "n"); ok && choices > 0 {
			request.ChatChoices = choices
		}
	}
	if err := ValidateGenericRequest(root, headers, request); err != nil {
		return request, err
	}
	request.NativeClient = nativeClient(root, headers, code.Protocol(operation), false)
	// This is a rate estimate only; prompt tokens have no proven bound.
	request.Estimate = max(1, int64(len(body))/4)
	for _, name := range caps {
		if cap, ok := capCount(operation, field(root, name)); ok && cap > 0 && cap <= 1<<32 {
			request.OutputCap = cap
			request.Estimate += cap
			break
		}
	}
	return request, nil
}

func capCount(operation string, value oif.Value) (int64, bool) {
	if operation == string(code.ProtocolChat) {
		return wire.Count(value)
	}
	n, err := strconv.ParseInt(value.Raw(), 10, 64)
	return n, err == nil
}

func count(value oif.Value) *int64 {
	if value.Kind() != oif.Number {
		return nil
	}
	n, err := strconv.ParseInt(value.Raw(), 10, 64)
	if err != nil || n < 0 || n > 1<<53-1 {
		return nil
	}
	return &n
}
