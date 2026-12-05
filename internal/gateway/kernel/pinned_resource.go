package kernel

import (
	"cmp"
	"context"
	"net/http"
	"net/url"

	"github.com/tyk-swe/olp/internal/gateway/fault"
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

func (s *Server) ReadPinnedResource(ctx context.Context, x *Call, p *Pin, request PinnedResourceRequest) ([]byte, *PinnedExchange, *fault.Error) {
	endpoint, err := ResourceURL(p.Provider.Connector(), p.Model, request.Path, request.Query)
	if err != nil {
		message := cmp.Or(request.AddressMessage, "The provider address could not be resolved.")
		return nil, nil, fault.ServerError(http.StatusBadGateway, "upstream_error", message)
	}
	response, failure := s.PinnedDo(ctx, x, p, request.Method, endpoint, request.Body, request.ContentType)
	if failure != nil {
		if failure.Status == http.StatusNotFound && request.NotFound != nil {
			return nil, nil, request.NotFound()
		}
		return nil, nil, UpstreamError(failure)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := response.ReadBody(s.Config.MaxResponseBytes)
	if err != nil {
		message := cmp.Or(request.ReadMessage, "The provider response could not be read.")
		return nil, nil, fault.ServerError(http.StatusBadGateway, "upstream_error", message)
	}
	return body, response.Exchange, nil
}
