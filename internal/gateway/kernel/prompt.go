package kernel

import (
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/release"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/prompts"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type ParsedRequest struct {
	Request   *wire.Request
	Reference *usage.PromptReference
	Decoded   int64
}

func (s *Inference) parsePrompt(x *Run, family wire.Format, body []byte, pathModel string, authorize func(*routing.Route) *fault.Error) (ParsedRequest, *fault.Error) {
	doc, err := protocols.ParseSource(family, body)
	if err != nil {
		return ParsedRequest{}, fault.Request(err)
	}
	return s.parsePromptDocument(x.Identity.release, x.Input.body, family, doc, pathModel, authorize, nil)
}

func (s *Inference) parsePromptDocument(rel *release.Release, body *ingress.MeasuredBody, family wire.Format, doc oif.Document, pathModel string, authorize func(*routing.Route) *fault.Error, bindings []oif.Change) (ParsedRequest, *fault.Error) {
	expanded, prompt, promptErr := prompts.Expand(prompts.Scope{
		Snapshot: rel.Snapshot(), MaxBodyBytes: s.Config.MaxBodyBytes,
		Admit: func(route *routing.Route) *fault.Error {
			if e := authorize(route); e != nil {
				return e
			}
			return checkBody(rel, body, route)
		},
	}, family, doc, pathModel)
	if promptErr != nil {
		return ParsedRequest{}, promptErr
	}
	bound, err := oif.Apply(expanded, bindings)
	if err != nil {
		return ParsedRequest{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The prompt could not be prepared.")
	}
	parsed, err := protocols.ParseDocument(family, bound, pathModel)
	if err != nil {
		return ParsedRequest{}, fault.Request(err)
	}
	return ParsedRequest{Request: parsed, Reference: prompt, Decoded: int64(max(expanded.Len(), bound.Len()))}, nil
}
