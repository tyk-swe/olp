package wire

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func IsResponsesItemReference(item oif.Value) bool {
	if item.Kind() != oif.Object {
		return false
	}
	kind := ""
	if field, ok := item.Lookup("type"); ok {
		if text, valid := field.Text(); valid {
			kind = text
		}
	}
	if kind == "item_reference" {
		return true
	}
	if kind != "" {
		return false
	}
	id, hasID := item.Lookup("id")
	if !hasID || id.Kind() == oif.Null {
		return false
	}
	_, hasRole := item.Lookup("role")
	_, hasContent := item.Lookup("content")
	return !hasRole && !hasContent
}

// Request retains an immutable source and the envelope understood by routing.
// A transformation returns a new request or an error and never damages its input.
type Request struct {
	Family            Format
	Route             string
	Stream            bool
	IncludeUsage      bool
	source            oif.Request
	validatedDocument oif.Document
	validatedFormat   Format
	validated         bool
}

func NewRequest(format Format, route string, stream bool, doc oif.Document) (*Request, error) {
	source, err := oif.NewRequest(Descriptor(format, stream), doc)
	if err != nil {
		return nil, err
	}
	return &Request{Family: format, Route: route, Stream: stream, source: source}, nil
}

func (r *Request) Field(name string) json.RawMessage {
	value, _ := r.source.Document().Root().Lookup(name)
	return value.Bytes()
}
func (r *Request) OIF() oif.Request                     { return r.source }
func (r *Request) Document() map[string]json.RawMessage { return r.source.Document().Fields() }

func (r *Request) WithField(name string, value json.RawMessage) (*Request, error) {
	source, err := r.source.WithChanges(oif.Change{Pointer: oif.Pointer("", name), Value: string(value), Origin: oif.ResourceBinding, Reason: "gateway resource reference"})
	if err != nil {
		return nil, err
	}
	out := *r
	out.source = source
	return &out, nil
}

// WithoutSourceMember drops a member the gateway consumes itself. It leaves the
// immutable source rather than becoming an overlay, so strict routes still see
// untransformed caller input. It must run before any overlay is applied.
func (r *Request) WithoutSourceMember(pointer string) (*Request, error) {
	doc, err := oif.Apply(r.source.Document(), []oif.Change{{Pointer: pointer, Remove: true, Origin: oif.ResourceBinding, Reason: "gateway control"}})
	if err != nil {
		return nil, err
	}
	source, err := oif.NewRequest(r.source.Descriptor(), doc)
	if err != nil {
		return nil, err
	}
	out := *r
	out.source = source
	return &out, nil
}

// WithResourceBindings overlays exact, dialect-owned reference positions. The
// caller must establish live resource authority before invoking it; identity
// preparation independently checks the dialect's declared pointer patterns.
func (r *Request) WithResourceBindings(changes ...oif.Change) (*Request, error) {
	for i := range changes {
		changes[i].Origin = oif.ResourceBinding
	}
	source, err := r.source.WithChanges(changes...)
	if err != nil {
		return nil, err
	}
	out := *r
	out.source = source
	return &out, nil
}

// Validated records codec validation of this exact document and format.
// Derived documents cannot reuse it; codecs still validate applied defaults.
func (r *Request) Validated() *Request {
	out := *r
	out.source = out.source.WithDescriptor(Descriptor(out.Family, out.Stream))
	out.validatedDocument = r.source.Document()
	out.validatedFormat = r.Family
	out.validated = true
	return &out
}
func (r *Request) IsValidated() bool {
	return r.validated && r.validatedFormat == r.Family && r.validatedDocument == r.source.Document()
}
