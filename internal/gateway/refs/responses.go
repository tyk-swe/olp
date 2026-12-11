package refs

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/resources"
)

const responseContractVersion = "native-responses-v2"

type StoredResponseContract struct {
	Version            string      `json:"version"`
	Receipt            oif.Receipt `json:"receipt"`
	Binding            string      `json:"binding"`
	PreviousUpstreamID string      `json:"previous_upstream_id,omitempty"`
}

type ResponseProjection struct {
	UpstreamID, LocalID, Route      string
	PreviousUpstream, PreviousLocal string
}

// NativeResponse owns the validated provider result independently of the local
// identity overlays. Native completion and accounting survive a later binding
// or projection refusal; the immutable source stays available for both.
type NativeResponse struct {
	source     oif.Document
	value      oif.Value
	pointer    string
	upstreamID string
}

func ValidateNativeResponse(source oif.Document, pointer, expectedID string) (NativeResponse, error) {
	value, present := source.Lookup(pointer)
	if !present || value.Kind() != oif.Object {
		return NativeResponse{}, resources.ErrContract
	}
	id, present := value.Lookup("id")
	upstream, valid := id.Text()
	if !present || !valid || upstream == "" || upstream != expectedID {
		return NativeResponse{}, resources.ErrContract
	}
	if object, present := value.Lookup("object"); present {
		kind, valid := object.Text()
		if !valid || kind != "response" {
			return NativeResponse{}, resources.ErrContract
		}
	}
	if state, present := value.Lookup("status"); present {
		status, valid := state.Text()
		if !valid || !wire.ValidResponseStatus(status) {
			return NativeResponse{}, resources.ErrContract
		}
		if status == "completed" {
			output, present := value.Lookup("output")
			if !present || output.Kind() != oif.Array {
				return NativeResponse{}, resources.ErrContract
			}
		}
	}
	if output, present := value.Lookup("output"); present && output.Kind() != oif.Array {
		return NativeResponse{}, resources.ErrContract
	}
	return NativeResponse{source: source, value: value, pointer: pointer, upstreamID: upstream}, nil
}

func (r NativeResponse) Project(p ResponseProjection) (oif.Document, error) {
	if p.UpstreamID != r.upstreamID {
		return oif.Document{}, resources.ErrContract
	}
	value, pointer := r.value, r.pointer
	changes := []oif.Change{{Pointer: pointer + "/id", Value: QuotedResponseID(p.LocalID), Origin: oif.ResourceBinding, Reason: "owner-scoped retained response"}}
	if _, present := value.Lookup("model"); present {
		changes = append(changes, oif.Change{Pointer: pointer + "/model", Value: QuotedResponseID(p.Route), Origin: oif.IdentityBinding, Reason: "published response model"})
	}
	if previous, present := value.Lookup("previous_response_id"); present && previous.Kind() != oif.Null {
		upstream, valid := previous.Text()
		if !valid || p.PreviousLocal == "" || upstream != p.PreviousUpstream {
			return oif.Document{}, resources.ErrContract
		}
		changes = append(changes, oif.Change{Pointer: pointer + "/previous_response_id", Value: QuotedResponseID(p.PreviousLocal), Origin: oif.ResourceBinding, Reason: "owner-scoped prior response"})
	}
	projected, err := oif.Apply(r.source, changes)
	if err != nil {
		return oif.Document{}, &LocalRefusal{Cause: err}
	}
	return projected, nil
}

func (p ResponseProjection) Project(source oif.Document, pointer string) (oif.Document, error) {
	native, err := ValidateNativeResponse(source, pointer, p.UpstreamID)
	if err != nil {
		return oif.Document{}, err
	}
	return native.Project(p)
}

func (s *Service) ReadResponseResource(ctx context.Context, owner, id string) (*resources.Resource, *StoredResponseContract, error) {
	if !strings.HasPrefix(id, resources.KindStrictResponse+"_") {
		r, err := s.store.Get(ctx, resources.KindResponse, owner, id)
		return r, nil, err
	}
	r, payload, err := s.contracts.ReadContract(ctx, resources.KindStrictResponse, owner, id)
	if err != nil {
		return nil, nil, err
	}
	var contract StoredResponseContract
	if json.Unmarshal(payload, &contract) != nil || contract.Version != responseContractVersion || contract.Binding == "" || contract.Receipt.Obligations.Continuation != "native_response_resource" {
		return nil, nil, resources.ErrContract
	}
	return r, &contract, nil
}

func StoreRequested(parsed *wire.Request) bool {
	raw := parsed.Field("store")
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true
	}
	var store bool
	return json.Unmarshal(raw, &store) == nil && store
}

func metadataFields() [5]string {
	return [5]string{"object", "status", "status_details", "created_at", "expires_at"}
}

func (s *Service) PreviousResponseLocal(ctx context.Context, identity resources.NativeIdentity, pin *resources.Resource, upstream string) string {
	if pin != nil && pin.UpstreamID == upstream {
		return pin.ID
	}
	if s.store == nil {
		return ""
	}
	identity.UpstreamID = upstream
	res, err := s.store.GetByUpstream(ctx, identity)
	if err != nil {
		return ""
	}
	return res.ID
}

// MapPreviousResponse maps a non-strict response object's echoed
// previous_response_id so callers only see gateway-owned response ids.
func (s *Service) MapPreviousResponse(ctx context.Context, body []byte, identity resources.NativeIdentity, pin *resources.Resource) ([]byte, error) {
	upstream, ok := upstreamString(body, "previous_response_id")
	if !ok {
		return body, nil
	}
	return rewritePrevious(body, s.PreviousResponseLocal(ctx, identity, pin, upstream))
}

func BackgroundRequested(parsed *wire.Request) bool {
	var background bool
	return json.Unmarshal(parsed.Field("background"), &background) == nil && background
}

type LocalRefusal struct{ Cause error }

func (e *LocalRefusal) Error() string {
	return "stored response projection or persistence failed"
}

func (e *LocalRefusal) Unwrap() error { return e.Cause }
