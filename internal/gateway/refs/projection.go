package refs

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func (projection ResponseProjection) ProjectEvent(doc oif.Document, response oif.Value, strict bool, previous func(string) string) (oif.Document, error) {
	if strict {
		return projection.Project(doc, "/response")
	}
	return projection.projectNonStrict(doc, response, "/response", previous)
}

func (projection ResponseProjection) projectNonStrict(doc oif.Document, response oif.Value, prefix string, previous func(string) string) (oif.Document, error) {
	local, err := json.Marshal(projection.LocalID)
	if err != nil {
		return oif.Document{}, err
	}
	changes := []oif.Change{{Pointer: prefix + "/id", Value: string(local), Origin: oif.ResourceBinding, Reason: "owner-scoped retained response"}}
	if prior, present := response.Lookup("previous_response_id"); present {
		if upstream, valid := prior.Text(); valid && upstream != "" {
			value := "null"
			if previous != nil {
				if mappedID := previous(upstream); mappedID != "" {
					value = QuotedResponseID(mappedID)
				}
			}
			changes = append(changes, oif.Change{Pointer: prefix + "/previous_response_id", Value: value, Origin: oif.ResourceBinding, Reason: "owner-scoped prior response"})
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
	doc, err := oif.ParseJSON(payload, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(frame) + 2048})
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
