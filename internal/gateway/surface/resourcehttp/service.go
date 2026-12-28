package resourcehttp

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type SurfaceDependencies struct {
	Entry    *kernel.Admission
	Plan     *kernel.Planner
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Sessions *kernel.Sessions
	Egress   *egress.Policy
	Log      *slog.Logger
	Infer    func(wire.Format, kernel.InferenceOptions) http.HandlerFunc
	Limits   func(authority.Authority, *kernel.Pin, *routing.Route) *fault.Error
}

type Dependencies struct {
	Entry    *kernel.Admission
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Log      *slog.Logger
}

type Service struct {
	*pinned.Service
	kernel  Dependencies
	spool   *staging.Spool
	uploads *staging.Admission
}

func New(k Dependencies, spool *staging.Spool, uploads *staging.Admission) *Service {
	return &Service{Service: k.Retained.Pins, kernel: k, spool: spool, uploads: uploads}
}

type RetainedDispatchRequest struct {
	Call        *kernel.Run
	Pin         *kernel.Pin
	Endpoint    retained.Endpoint
	Resource    *resources.Resource
	Parent      *resources.Resource
	URL         string
	Body        []byte
	ContentType string
	Lifecycle   *resources.Lifecycle
	Fail        func(*fault.Error)
}

type PinnedResourceRequest struct {
	Method         string
	Path           string
	Query          url.Values
	Body           []byte
	ContentType    string
	AddressMessage string
	ReadMessage    string
	NotFound       func() *fault.Error
}

func (s *Service) OpenPinnedResource(ctx context.Context, x *kernel.Run, p *kernel.Pin, request PinnedResourceRequest) (*kernel.PinnedResponse, *fault.Error) {
	endpoint, err := p.Provider.Connector().ResourceURL(p.Model, request.Path, request.Query)
	if err != nil {
		message := cmp.Or(request.AddressMessage, "The provider address could not be resolved.")
		return nil, fault.ServerError(http.StatusBadGateway, "upstream_error", message)
	}
	response, failure := s.kernel.Retained.PinnedDo(ctx, x, p, request.Method, endpoint, request.Body, request.ContentType)
	if failure != nil {
		if failure.Status == http.StatusNotFound && request.NotFound != nil {
			return nil, request.NotFound()
		}
		return nil, kernel.UpstreamError(failure)
	}
	return response, nil
}

func (s *Service) DoPinnedResource(ctx context.Context, x *kernel.Run, p *kernel.Pin, request PinnedResourceRequest) (*kernel.PinnedExchange, *fault.Error) {
	response, failure := s.OpenPinnedResource(ctx, x, p, request)
	if failure != nil {
		return nil, failure
	}
	_ = response.Body.Close()
	return response.Exchange, nil
}

func (s *Service) ReadPinnedResource(ctx context.Context, x *kernel.Run, p *kernel.Pin, request PinnedResourceRequest) ([]byte, *kernel.PinnedExchange, *fault.Error) {
	response, failure := s.OpenPinnedResource(ctx, x, p, request)
	if failure != nil {
		return nil, nil, failure
	}
	defer func() { _ = response.Body.Close() }()
	body, err := response.ReadBody(s.kernel.Entry.Config.MaxResponseBytes)
	if err != nil {
		message := cmp.Or(request.ReadMessage, "The provider response could not be read.")
		return nil, nil, fault.ServerError(http.StatusBadGateway, "upstream_error", message)
	}
	return body, response.Exchange, nil
}

func (s *Service) PostPinnedEmptyJSON(ctx context.Context, x *kernel.Run, p *kernel.Pin, endpoint string) *fault.Error {
	response, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodPost, endpoint, []byte(`{}`), "application/json")
	if failure != nil {
		return kernel.UpstreamError(failure)
	}
	_ = response.Body.Close()
	response.Exchange.Complete(kernel.ClassSuccess)
	return nil
}

func (s *Service) SendBatch(ctx context.Context, x *kernel.Run, p *kernel.Pin, resourceID uuid.UUID, endpoint string, body []byte) ([]byte, *kernel.PinnedExchange, *fault.Error) {
	resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodPost, endpoint, body, "application/json")
	if failure != nil {
		return nil, nil, s.RejectBatch(ctx, resourceID, failure.Acceptance, kernel.UpstreamError(failure))
	}
	defer func() { _ = resp.Body.Close() }()

	result, err := resp.ReadBody(s.kernel.Entry.Config.MaxResponseBytes)
	if err != nil {
		return nil, nil, s.BatchSubmissionUnknown(ctx, resourceID, "The provider response could not be read. The batch may have been accepted.")
	}
	return result, resp.Exchange, nil
}
