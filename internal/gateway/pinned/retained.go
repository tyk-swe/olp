package pinned

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Service) RetainedPayloadDigest(endpoint retained.Endpoint, slug string, payload []byte) ([]byte, *fault.Error) {
	digester := s.digester
	if digester == nil {
		return nil, fault.ServerError(503, "authority_unavailable", "Resource submission identity is unavailable.")
	}
	return digester.Digest(secrets.RetainedSubmissionDigest, endpoint.Operation+"\x00"+endpoint.Kind+"\x00"+slug+"\x00"+string(payload)), nil
}

func (s *Service) RetainedSubmissionDigest(endpoint retained.Endpoint, slug string, body []byte) ([]byte, *fault.Error) {
	normalized, err := httpwire.NormalizeJSON(body)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "A valid JSON object is required.", nil)
	}
	return s.RetainedPayloadDigest(endpoint, slug, normalized)
}

func RetainedAffinity(resource *resources.Resource, p *Binding, route *routing.Route) bool {
	return resource != nil && resource.RouteSlug == route.Slug && resource.RouteRevisionID == route.RevisionID && resource.ProviderID == p.Provider.ID && resource.ProviderRevisionID == p.Provider.RevisionID && resource.TargetID == p.Target.ID && resource.SlotID == p.Slot.ID && refs.SameCredential(resource.CredentialID, p.Slot.CredentialID)
}

func (s *Service) RetainedResponseLimit() int64 {
	if s.maxResponseBytes > 0 && s.maxResponseBytes < RetainedBodyLimit {
		return s.maxResponseBytes
	}
	return RetainedBodyLimit
}

func RetainedPublicError(err *fault.Error, status int) *fault.Error {
	if err == nil {
		return fault.ServerError(http.StatusBadGateway, "provider_resource_error", "The provider could not complete this resource operation.")
	}
	out := *err
	out.Param = nil
	if out.Code == "upstream_authentication_failed" || out.Code == "upstream_permission_denied" {
		if out.Status == 0 || out.Status == http.StatusUnauthorized || out.Status == http.StatusForbidden {
			out.Status = http.StatusBadGateway
		}
		return &out
	}
	if status >= http.StatusBadRequest && status <= 599 && status != http.StatusUnauthorized && status != http.StatusForbidden {
		out.Status = status
	}
	if out.Status == 0 || out.Status == http.StatusUnauthorized || out.Status == http.StatusForbidden {
		out.Status = http.StatusBadGateway
	}
	out.Message = "The provider could not complete this resource operation."
	out.Code = "provider_resource_error"
	out.Type = "provider_error"
	return &out
}

const RetainedBodyLimit = 4 << 20

func (s *Service) SettleFence(ctx context.Context, settle func(context.Context) error) {
	commit, cancel := refs.CommitContext(ctx)
	defer cancel()
	if err := settle(commit); err != nil {
		s.log.Warn("retained resource fence not settled", "error", err.Error())
	}
}

type UsageObserver interface {
	ObserveUsage(*wire.Usage, bool)
	ObserveTokenlessUsage()
}

func ObserveRetainedUsage(exchange UsageObserver, source oif.Document, generation bool) error {
	if !generation {
		// A completed control/search request has no generated tokens. Its
		// per-request price still applies through observed request usage.
		exchange.ObserveTokenlessUsage()
		return nil
	}
	observation, err := openai.ObserveResponseDocumentUsage(source)
	if err != nil {
		return err
	}
	if observation.Usage == nil {
		return &wire.ProtocolError{Detail: "compaction response is missing usage"}
	}
	// Compaction is a terminal unary result and has no response status field.
	exchange.ObserveUsage(observation.Usage, true)
	return nil
}
