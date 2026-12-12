package resourcehttp

import (
	"cmp"
	"context"
	"net/http"
	"net/url"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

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
	endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, request.Path, request.Query)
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
