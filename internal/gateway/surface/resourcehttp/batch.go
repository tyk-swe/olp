package resourcehttp

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

func (s *Service) SendBatch(ctx context.Context, x *kernel.Call, p *kernel.Pin, resourceID uuid.UUID, endpoint string, body []byte) ([]byte, *kernel.PinnedExchange, *fault.Error) {
	resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodPost, endpoint, body, "application/json")
	if failure != nil {
		return nil, nil, s.RejectBatch(ctx, resourceID, failure.Acceptance, kernel.UpstreamError(failure))
	}
	defer func() { _ = resp.Body.Close() }()

	result, err := resp.ReadBody(s.kernel.Config.MaxResponseBytes)
	if err != nil {
		return nil, nil, s.BatchSubmissionUnknown(ctx, resourceID, "The provider response could not be read. The batch may have been accepted.")
	}
	return result, resp.Exchange, nil
}
