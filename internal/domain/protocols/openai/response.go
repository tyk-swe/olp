package openai

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type ResponseUsageObservation struct {
	Status   string
	Usage    *wire.Usage
	Complete bool
}

func ObserveResponseUsage(body []byte) (ResponseUsageObservation, error) {
	source, err := liftResult(wire.Responses, body)
	if err != nil {
		return ResponseUsageObservation{}, err
	}
	return ObserveResponseDocumentUsage(source.Source())
}

func ObserveResponseDocumentUsage(source oif.Document) (ResponseUsageObservation, error) {
	root := source.Root()
	if root.Kind() != oif.Object {
		return ResponseUsageObservation{}, &wire.ProtocolError{Detail: "response is not a JSON object"}
	}
	return observeResponseValueUsage(root)
}

func observeResponseValueUsage(root oif.Value) (ResponseUsageObservation, error) {
	observation := ResponseUsageObservation{}
	if statusVal, present := root.Lookup("status"); present && statusVal.Kind() != oif.Null {
		status, ok := statusVal.Text()
		if !ok || status == "" {
			return ResponseUsageObservation{}, &wire.ProtocolError{Detail: "response status is not a nonempty string"}
		}
		observation.Status = status
	}
	usageVal, _ := root.Lookup("usage")
	var err error
	if observation.Usage, err = responseUsageValue(usageVal); err != nil {
		return ResponseUsageObservation{}, err
	}
	if observation.Usage != nil {
		if output, present := root.Lookup("output"); present {
			observation.Usage.ToolCalls = responseToolCallsDocument(output)
		}
	}
	if wire.ResponseStatusFinished(observation.Status) {
		observation.Complete = observation.Usage != nil
	}
	return observation, nil
}

func ObserveResponseEventUsage(event oif.Event) (ResponseUsageObservation, bool, error) {
	var stream ResponseStreamUsage
	return stream.Observe(event)
}

type ResponseStreamUsage struct {
	searches map[int64]string
	overflow bool
}

func (s *ResponseStreamUsage) Observe(event oif.Event) (ResponseUsageObservation, bool, error) {
	root := event.Source().Root()
	kind, _ := wire.FieldString(root, "type")
	observed, err := s.observeValue(root, kind)
	if err != nil {
		return ResponseUsageObservation{}, observed.lifecycle, err
	}
	return observed.usage, observed.lifecycle, nil
}

func (s *ResponseStreamUsage) observeValue(root oif.Value, kind string) (responseEventValue, error) {
	if kind == "response.output_item.done" {
		index, ok := wire.FieldCount(root, "output_index")
		name := completedSearch(wire.Field(root, "item"))
		if !ok || name == "" || s.searches[index] != "" {
			return responseEventValue{}, nil
		}
		if len(s.searches) >= maxAggregateItems {
			s.overflow = true
			return responseEventValue{}, nil
		}
		if s.searches == nil {
			s.searches = make(map[int64]string)
		}
		s.searches[index] = name
		return responseEventValue{}, nil
	}
	observed, err := observeResponseEventValue(root, kind)
	if err != nil || !observed.usage.Complete || len(s.searches) == 0 {
		return observed, err
	}
	output := wire.Field(observed.response, "output")
	if output.Kind() != oif.Array || output.Len() != 0 {
		return observed, nil
	}
	if s.overflow {
		return observed, wire.ErrAggregateTooLarge
	}
	calls := make(map[string]int64)
	for _, name := range s.searches {
		calls[name]++
	}
	observed.usage.Usage.ToolCalls = calls
	return observed, nil
}

type responseEventValue struct {
	lifecycle bool
	response  oif.Value
	usage     ResponseUsageObservation
}

func observeResponseEventValue(root oif.Value, kind string) (responseEventValue, error) {
	observed := responseEventValue{}
	if !wire.IsResponseLifecycleEvent(kind) {
		return observed, nil
	}
	observed.lifecycle = true
	respVal, present := root.Lookup("response")
	if !present || respVal.Kind() == oif.Null {
		if wire.IsTerminalResponseEvent(kind) {
			return observed, &wire.ProtocolError{Detail: "terminal event has no response object"}
		}
		switch kind {
		case "response.created":
			observed.usage.Status = "in_progress"
		case "response.queued", "response.in_progress":
			observed.usage.Status = strings.TrimPrefix(kind, "response.")
		}
		return observed, nil
	}
	if respVal.Kind() != oif.Object {
		return observed, &wire.ProtocolError{Detail: "lifecycle event has no response object"}
	}
	observed.response = respVal
	if wire.IsTerminalResponseEvent(kind) {
		if stVal, present := respVal.Lookup("status"); present && stVal.Kind() == oif.Null {
			return observed, &wire.ProtocolError{Detail: "terminal response has an invalid status"}
		}
	}
	var err error
	if observed.usage, err = observeResponseValueUsage(respVal); err != nil {
		return observed, err
	}
	status := observed.usage.Status
	switch kind {
	case "response.created":
		if status != "queued" {
			status = "in_progress"
		}
		observed.usage.Status = status
		observed.usage.Complete = false
	case "response.queued", "response.in_progress":
		observed.usage.Status = strings.TrimPrefix(kind, "response.")
		observed.usage.Complete = false
	default:
		expected := strings.TrimPrefix(kind, "response.")
		if status != "" && status != expected && wire.ValidResponseStatus(status) {
			return observed, &wire.ProtocolError{Detail: "lifecycle event disagrees with response status"}
		}
		observed.usage.Status = expected
		observed.usage.Complete = observed.usage.Usage != nil
	}
	return observed, nil
}

func ParseErrorBody(body []byte) *wire.UpstreamError {
	type envelope struct {
		Error  json.RawMessage `json:"error"`
		Errors json.RawMessage `json:"errors"`
		Name   string          `json:"name"`
	}
	var single envelope
	if json.Unmarshal(body, &single) != nil {
		var wrapped []envelope
		if json.Unmarshal(body, &wrapped) != nil || len(wrapped) != 1 {
			return nil
		}
		single = wrapped[0]
	}
	var listed []json.RawMessage
	if len(single.Error) == 0 && json.Unmarshal(single.Errors, &listed) == nil && len(listed) > 0 {
		stated := errorObject(listed[0])
		if stated != nil && stated.Type == "" && single.Name != "" {
			stated.Type = single.Name
		}
		return stated
	}
	if len(single.Error) == 0 {
		return nil
	}
	return errorObject(single.Error)
}

func errorObject(raw json.RawMessage) *wire.UpstreamError {
	var message string
	if json.Unmarshal(raw, &message) == nil {
		return &wire.UpstreamError{Message: message}
	}
	var detail struct {
		Type    string          `json:"type"`
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Status  string          `json:"status"`
		Name    string          `json:"name"`
	}
	if json.Unmarshal(raw, &detail) != nil {
		return nil
	}
	code := strings.Trim(string(detail.Code), `"`)
	if code == "null" {
		code = ""
	}
	if detail.Type == "" {
		detail.Type = detail.Status
	}
	if detail.Type == "" {
		detail.Type = detail.Name
	}
	return &wire.UpstreamError{Type: detail.Type, Code: code, Message: detail.Message}
}

// DecodeChat validates a unary chat completion and rewrites its model to the route.
func DecodeChat(body []byte, route string, target wire.Format) (*wire.Completion, error) {
	source, err := liftResult(wire.Chat, body)
	if err != nil {
		return nil, err
	}
	doc := source.Source()
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, &wire.ProtocolError{Detail: "chat completion is not a JSON object"}
	}
	if errVal, present := root.Lookup("error"); present && errVal.Kind() != oif.Null {
		if upstream := errorObjectValue(errVal); upstream != nil {
			return nil, upstream
		}
	}
	choices, _ := root.Lookup("choices")
	if choices.Kind() != oif.Array || choices.Len() == 0 {
		return nil, &wire.ProtocolError{Detail: "chat completion has no choices"}
	}
	c := &wire.Completion{Native: source}
	if id, ok := wire.FieldString(root, "id"); ok {
		c.UpstreamID = strings.Clone(id)
	}
	if model, ok := wire.FieldString(root, "model"); ok {
		c.ProviderModel = strings.Clone(model)
	}
	var changes []oif.Change
	for i := range choices.Len() {
		if choice := choices.Elem(i); choice.Kind() == oif.Object && wire.Field(choice, "index").Kind() == oif.Absent {
			changes = append(changes, oif.Change{Pointer: "/choices/" + strconv.Itoa(i) + "/index", Value: strconv.Itoa(i), Origin: oif.OperationDefault, Reason: "missing choice index defaults to position"})
		}
	}
	if len(changes) > 0 {
		doc, err = oif.Apply(doc, changes)
		if err != nil {
			return nil, err
		}
		root = doc.Root()
		choices = wire.Field(root, "choices")
	}
	if err := decodeChatChoices(c, choices); err != nil {
		return nil, err
	}
	usageVal, _ := root.Lookup("usage")
	if c.Usage, err = chatUsageValue(usageVal); err != nil {
		return nil, err
	}
	if published, err := oif.ApplySorted(doc, []oif.Change{{Pointer: "/model", Value: wire.QuoteJSON(route), Origin: oif.IdentityBinding, Reason: "published response model"}}); err == nil {
		c.SetDocument(published)
	} else {
		c.SetBody(wire.SortedJSON(doc.Raw(), root, "model", wire.QuoteJSON(route), true, ""))
	}
	return c, nil
}

func decodeChatChoices(c *wire.Completion, choices oif.Value) error {
	count := choices.Len()
	var seen map[int64]bool
	if count > 1 {
		seen = make(map[int64]bool, count)
	}
	for i := range count {
		choice := choices.Elem(i)
		if choice.Kind() != oif.Object {
			return &wire.ProtocolError{Detail: "choice is not an object"}
		}
		index, ok := wire.FieldCount(choice, "index")
		if !ok || seen[index] {
			return &wire.ProtocolError{Detail: "choice index must be a unique non-negative integer"}
		}
		if seen != nil {
			seen[index] = true
		}
		finish := ""
		if reasonVal, present := choice.Lookup("finish_reason"); present && reasonVal.Kind() != oif.Null {
			var valid bool
			if finish, valid = reasonVal.Text(); !valid {
				return &wire.ProtocolError{Detail: "choice finish_reason is not a string"}
			}
		}
		message, ok := choice.Lookup("message")
		if !ok || message.Kind() != oif.Object {
			return &wire.ProtocolError{Detail: "choice message is not an object"}
		}
		if role := wire.Field(message, "role"); wire.Present(role) && role.Kind() != oif.String {
			return &wire.ProtocolError{Detail: "choice message role is not a string"}
		}
		contentVal, hasContent := message.Lookup("content")
		var content string
		if hasContent && contentVal.Kind() != oif.Null {
			var valid bool
			if content, valid = wire.ChatContentText(contentVal); !valid {
				return &wire.ProtocolError{Detail: "message content is not a string, array, or null"}
			}
		}
		refusalVal, hasRefusal := message.Lookup("refusal")
		var refusal string
		if hasRefusal && refusalVal.Kind() != oif.Null {
			var valid bool
			if refusal, valid = refusalVal.Text(); !valid {
				return &wire.ProtocolError{Detail: "message refusal is not a string or null"}
			}
		}
		hasToolCalls := false
		if calls, present := message.Lookup("tool_calls"); present && calls.Kind() != oif.Null {
			if calls.Kind() != oif.Array {
				return &wire.ProtocolError{Detail: "message tool_calls is not an array"}
			}
			for j := range calls.Len() {
				call := calls.Elem(j)
				if call.Kind() != oif.Object {
					return &wire.ProtocolError{Detail: "tool call is not an object"}
				}
				hasToolCalls = true
				if i == 0 {
					c.ToolCalls = append(c.ToolCalls, chatToolCallValue(call))
				}
			}
		}
		if finish == "" {
			if hasToolCalls {
				finish = "tool_calls"
			} else {
				finish = "stop"
			}
		}
		if i == 0 {
			c.FinishReason = strings.Clone(finish)
			c.OutputText = content
			c.ReasoningText = wire.ChatReasoningText(message)
			c.Refusal = refusal
		}
	}
	return nil
}

func chatToolCallValue(call oif.Value) wire.ToolCall {
	var tc wire.ToolCall
	if id, ok := wire.FieldString(call, "id"); ok {
		tc.ID = strings.Clone(id)
	}
	if function, present := call.Lookup("function"); present && function.Kind() == oif.Object {
		if name, ok := wire.FieldString(function, "name"); ok {
			tc.Name = strings.Clone(name)
		}
		if args, ok := wire.FieldString(function, "arguments"); ok {
			tc.Arguments = strings.Clone(args)
		}
	}
	return tc
}
