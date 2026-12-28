package prompts

import (
	"errors"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type Scope struct {
	Snapshot     *routing.View
	MaxBodyBytes int64
	Admit        func(*routing.Route) *fault.Error
	AffinityKey  string
	RequestID    string
}

func Referenced(doc oif.Document, family wire.Format) bool {
	_, found := referenceIn(doc, family)
	return found
}

func inputLimit(routeLimit *int64, installationLimit int64) int64 {
	if routeLimit == nil {
		return installationLimit
	}
	return min(*routeLimit, installationLimit)
}

func Expand(scope Scope, family wire.Format, doc oif.Document, pathModel string) (oif.Document, *usage.PromptReference, *fault.Error) {
	ref, found := referenceIn(doc, family)
	if !found {
		return doc, nil, nil
	}
	chosen, e := ref.selection(doc, family)
	if e != nil {
		return oif.Document{}, nil, e
	}
	route, e := scope.route(doc, family, pathModel, ref)
	if e != nil {
		return oif.Document{}, nil, e
	}
	revision, found := scope.revision(route, publicationID(family, chosen.ID), chosen)
	if !found {
		return oif.Document{}, nil, ref.invalid("The published prompt revision was not found for this project.")
	}
	affinity := scope.affinity(chosen)
	resolver := func(partial prompts.PartialRef) (*prompts.Definition, error) {
		if route.ProjectID == nil || scope.Snapshot == nil {
			return nil, prompts.ErrTemplate
		}
		target, ok := scope.Snapshot.SelectPromptPublication(*route.ProjectID, partial.PublicationID, partial.RevisionID, partial.Label, []byte(affinity))
		if !ok || target.Definition.Prompt == nil {
			return nil, prompts.ErrTemplate
		}
		return target.Definition.Prompt, nil
	}
	renderLimit := min(inputLimit(route.MaxBodyBytes, scope.MaxBodyBytes), int64(prompts.MaxTemplateBytes))
	rendered, err := revision.Definition.Prompt.RenderJSONMessagesWithPartials(chosen.Variables, renderLimit, resolver)
	if errors.Is(err, prompts.ErrRenderTooLarge) {
		return oif.Document{}, nil, ingress.BodyTooLarge()
	}
	if err != nil {
		return oif.Document{}, nil, ref.invalid("Prompt variables do not match the published definition.")
	}
	expanded, err := ref.replace(doc, family, rendered, revision.Definition.Prompt.DefaultParameters)
	if err != nil {
		return oif.Document{}, nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The prompt could not be prepared.")
	}
	if int64(expanded.Len()) > scope.MaxBodyBytes {
		return oif.Document{}, nil, ingress.BodyTooLarge()
	}
	return expanded, &usage.PromptReference{ID: revision.PublicationID, RevisionID: revision.ID, Label: chosen.Label}, nil
}

func (scope Scope) route(doc oif.Document, family wire.Format, pathModel string, ref reference) (routing.Route, *fault.Error) {
	slug, e := routeSlug(doc, family, pathModel)
	if e != nil {
		return routing.Route{}, e
	}
	if scope.Snapshot == nil {
		return routing.Route{}, fault.ServerError(http.StatusServiceUnavailable, "runtime_unavailable", "No runtime release is available.")
	}
	route, found := scope.Snapshot.FindRoute(slug)
	if !found {
		return routing.Route{}, fault.ModelNotFound(slug)
	}
	if e := scope.Admit(&route); e != nil {
		return routing.Route{}, e
	}
	if route.Fidelity.Strict() {
		return routing.Route{}, ref.invalid("Published prompts require a transformed route.")
	}
	return route, nil
}

func (scope Scope) affinity(chosen selection) string {
	affinity := chosen.AffinityKey
	if affinity == "" {
		affinity = scope.AffinityKey
	}
	if affinity == "" {
		affinity = scope.RequestID
	}
	return affinity
}

func (scope Scope) revision(route routing.Route, publication string, chosen selection) (agent.Revision, bool) {
	if route.ProjectID == nil {
		return agent.Revision{}, false
	}
	return scope.Snapshot.SelectPromptPublication(*route.ProjectID, publication, chosen.RevisionID, chosen.Label, []byte(scope.affinity(chosen)))
}

func (ref reference) replace(doc oif.Document, family wire.Format, rendered []prompts.Message, parameters *prompts.Parameters) (oif.Document, error) {
	defaulted, err := applyDefaults(doc, family, parameters)
	if err != nil {
		return oif.Document{}, err
	}
	conversation, system, err := liftSystem(family, rendered)
	if err != nil {
		return oif.Document{}, err
	}
	messages, err := encodeMessages(family, conversation)
	if err != nil {
		return oif.Document{}, err
	}
	return oif.Apply(defaulted, slices.Concat([]oif.Change{
		{Pointer: "/" + ref.param, Remove: true, Origin: oif.ResourceBinding, Reason: "prompt reference consumed"},
		{Pointer: "/" + ref.input, Value: string(messages), Origin: oif.ResourceBinding, Reason: "published prompt rendered"},
	}, system))
}
