package kernel

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

// The native stream codec has already validated the SSE event grammar and
// bound its model. A non-strict resource read overlays only the response ID
// and an echoed previous_response_id, which previous resolves to the caller's
// local id ("" withholds it); untouched extensions and numeric lexemes stay
// byte-identical.
func ProjectStoredResponseFrame(frame []byte, projection ResponseProjection, strict bool, previous func(string) string) ([]byte, *openai.ResponseUsageObservation, error) {
	i := bytes.Index(frame, []byte("\ndata: "))
	if i < 0 {
		return nil, nil, errors.New("response stream frame has no data")
	}
	payload := bytes.TrimSpace(frame[i+7:])
	doc, err := oif.ParseJSON(payload, oif.Limits{MaxBytes: len(frame) + 2048})
	if err != nil || doc.Root().Kind() != oif.Object {
		return nil, nil, errors.New("response stream frame is malformed")
	}
	nativeEvent, err := oif.NewEvent(wire.Descriptor(wire.Responses, true), doc, "", 0)
	if err != nil {
		return nil, nil, err
	}
	observation, lifecycle, err := openai.ObserveResponseEventUsage(nativeEvent)
	if err != nil {
		return nil, nil, err
	}
	if !lifecycle {
		return frame, nil, nil
	}
	response, present := doc.Root().Lookup("response")
	if !present {
		if isResponseLifecycleIdentityRequired(doc) {
			return nil, nil, errors.New("response lifecycle event has no resource identity")
		}
		return frame, nil, nil
	}
	if response.Kind() != oif.Object {
		return nil, nil, errors.New("response stream frame has no response object")
	}
	id, present := response.Lookup("id")
	identity, valid := id.Text()
	if !present || !valid || identity != projection.UpstreamID {
		return nil, nil, errors.New("response stream changed resource identity")
	}
	mapped, err := projectResponseEventDocument(doc, response, projection, strict, previous)
	if err != nil {
		return nil, &observation, err
	}
	return spliceSSEFrame(frame, i+7, mapped.Bytes()), &observation, nil
}

func isResponseLifecycleIdentityRequired(doc oif.Document) bool {
	kind, found := doc.Root().Lookup("type")
	if !found {
		return false
	}
	name, valid := kind.Text()
	return valid && (name == "response.created" || name == "response.in_progress" || name == "response.queued")
}

func projectResponseEventDocument(doc oif.Document, response oif.Value, projection ResponseProjection, strict bool, previous func(string) string) (oif.Document, error) {
	if strict {
		return projection.project(doc, "/response")
	}
	local, err := json.Marshal(projection.LocalID)
	if err != nil {
		return oif.Document{}, err
	}
	changes := []oif.Change{{Pointer: "/response/id", Value: string(local), Origin: oif.ResourceBinding, Reason: "owner-scoped retained response"}}
	if prior, present := response.Lookup("previous_response_id"); present {
		if upstream, valid := prior.Text(); valid && upstream != "" {
			value := "null"
			if previous != nil {
				if mappedID := previous(upstream); mappedID != "" {
					value = QuotedResponseID(mappedID)
				}
			}
			changes = append(changes, oif.Change{Pointer: "/response/previous_response_id", Value: value, Origin: oif.ResourceBinding, Reason: "owner-scoped prior response"})
		}
	}
	return oif.Apply(doc, changes)
}

func spliceSSEFrame(frame []byte, payloadOffset int, body []byte) []byte {
	out := make([]byte, 0, payloadOffset+len(body)+2)
	out = append(out, frame[:payloadOffset]...)
	out = append(out, body...)
	out = append(out, '\n', '\n')
	return out
}

func RedactFailedResponseFrame(frame []byte, credentials egress.Sensitive) ([]byte, error) {
	i := bytes.Index(frame, []byte("\ndata: "))
	if i < 0 || credentials.Contains(string(frame[:i])) {
		return nil, errors.New("failed response event has unsafe framing")
	}
	payload := bytes.TrimSpace(frame[i+7:])
	doc, err := oif.ParseJSON(payload, oif.Limits{MaxBytes: len(frame) + 2048})
	if err != nil || doc.Root().Kind() != oif.Object {
		return nil, errors.New("failed response event is malformed")
	}
	redacted, err := fault.RedactNativeFailureDocument(doc, credentials)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, i+7+redacted.Len()+2)
	out = append(out, frame[:i+7]...)
	out = append(out, redacted.Bytes()...)
	out = append(out, '\n', '\n')
	return out, nil
}
