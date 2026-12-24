package resourcehttp

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

type StagedDownload struct {
	Spool              *staging.Spool
	Filename           string
	DefaultContentType string
	MaxBytes           int64
	Label              string
	NotFound           func() *fault.Error
	Transform          func(context.Context, *staging.Artifact, *kernel.PinnedExchange) (*staging.Artifact, *fault.Error)
	ExtraHeaders       func(http.Header, *staging.Artifact)
}

func (s *Service) FetchAndDeliverStaged(ctx context.Context, w http.ResponseWriter, x *kernel.Run, p *kernel.Pin, endpoint string, opts StagedDownload) *fault.Error {
	resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodGet, endpoint, nil, "")
	if failure != nil {
		if failure.Status == http.StatusNotFound && opts.NotFound != nil {
			return opts.NotFound()
		}
		return kernel.UpstreamError(failure)
	}
	defer func() { _ = resp.Body.Close() }()
	return s.DeliverStagedResponse(ctx, w, x, resp, opts)
}

func (s *Service) ReadResourceBody(w http.ResponseWriter, r *http.Request) ([]byte, *fault.Error) {
	deadline := time.Now().Add(kernel.RequestBodyTimeout)
	if parent, ok := r.Context().Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(deadline); err != nil {
		return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The request body could not be bounded.")
	}
	body, failure := s.kernel.Entry.Gate.ReadBody(r)
	if failure == nil {
		_ = controller.SetReadDeadline(time.Time{})
	}
	// Failed reads keep their deadline while HTTP/1 drains the remaining body.
	return body, failure
}

func (s *Service) DeliverStagedResponse(ctx context.Context, w http.ResponseWriter, x *kernel.Run, resp *kernel.PinnedResponse, opts StagedDownload) *fault.Error {
	contentType := cmp.Or(resp.Header.Get("Content-Type"), opts.DefaultContentType, "application/octet-stream")
	limit := downloadLimit(opts.MaxBytes, s.kernel.Entry.Config.MaxResponseBytes)
	label := cmp.Or(opts.Label, "file")
	raw, err := resp.StageBody(ctx, opts.Spool, opts.Filename, contentType, limit)
	if err != nil {
		return stageDownloadFault(err, label)
	}
	defer func() { _ = opts.Spool.Remove(raw.Handle) }()
	if opts.Transform == nil {
		return s.deliverStagedArtifact(ctx, w, x, resp.Exchange, opts.Spool, raw, contentType, label, opts.ExtraHeaders)
	}
	transformed, faultErr := opts.Transform(ctx, raw, resp.Exchange)
	if faultErr != nil {
		return faultErr
	}
	if transformed == nil {
		return s.deliverStagedArtifact(ctx, w, x, resp.Exchange, opts.Spool, raw, contentType, label, opts.ExtraHeaders)
	}
	if transformed.Handle != raw.Handle {
		defer func() { _ = opts.Spool.Remove(transformed.Handle) }()
	}
	return s.deliverStagedArtifact(ctx, w, x, resp.Exchange, opts.Spool, transformed, contentType, label, opts.ExtraHeaders)
}

func (s *Service) deliverStagedArtifact(ctx context.Context, w http.ResponseWriter, x *kernel.Run, exchange *kernel.PinnedExchange, spool *staging.Spool, artifact *staging.Artifact, defaultType, label string, extraHeaders func(http.Header, *staging.Artifact)) *fault.Error {
	exchange.CompleteRetainedControl()
	opened, err := spool.Open(artifact.Handle)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "media_content_unavailable", "The staged "+label+" could not be read.")
	}
	defer func() { _ = opened.File.Close() }()
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout)); err != nil {
		return fault.ServerError(http.StatusInternalServerError, "internal_error", "The "+label+" response could not be bounded.")
	}
	setFileDownloadHeaders(w.Header(), cmp.Or(artifact.ContentType, defaultType), artifact.ContentLength)
	if extraHeaders != nil {
		extraHeaders(w.Header(), artifact)
	}
	s.kernel.Settle.DeliverResourceContent(context.WithoutCancel(ctx), w, x, exchange, opened.File, artifact.ContentLength, "The "+label+" response ended before all bytes were delivered.")
	return nil
}

func downloadLimit(limit, fallback int64) int64 {
	if limit > 0 {
		return limit
	}
	return fallback
}

func stageDownloadFault(err error, label string) *fault.Error {
	if _, tooLarge := errors.AsType[*staging.TooLargeError](err); tooLarge {
		return fault.ServerError(http.StatusBadGateway, "upstream_response_too_large", "The "+label+" exceeded the configured response bound.")
	}
	if errors.Is(err, staging.ErrUnavailable) && !errors.Is(err, staging.ErrSourceRead) {
		return fault.ServerError(http.StatusServiceUnavailable, "media_content_unavailable", "The bounded file spool is unavailable.")
	}
	return fault.ServerError(http.StatusBadGateway, "media_content_unavailable", "The "+label+" could not be staged.")
}

func setFileDownloadHeaders(h http.Header, contentType string, contentLength int64) {
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.FormatInt(contentLength, 10))
	h.Set("Content-Disposition", "attachment")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
}
