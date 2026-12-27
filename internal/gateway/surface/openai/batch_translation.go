package openai

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s surface) transformSpool(ctx context.Context, source *staging.Part, limit int64, contentType, taskName string, panicErr error, transform func(io.Reader, *io.PipeWriter) error) (*staging.Artifact, bool, error, error) {
	opened, err := s.spool.Open(source.Handle)
	if err != nil {
		return nil, true, err, nil
	}
	defer func() { _ = opened.File.Close() }()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		defer panics.Recover(s.kernel.Log, taskName, func(err error) {
			_ = writer.CloseWithError(err)
			if panicErr != nil {
				done <- panicErr
				return
			}
			done <- err
		})
		streamErr := transform(opened.File, writer)
		done <- streamErr
		_ = writer.CloseWithError(streamErr)
	}()
	artifact, spoolErr := s.spool.Put(ctx, staging.Upload{
		Filename: source.Filename, ContentType: cmp.Or(contentType, source.ContentType, "application/jsonl"), MaximumLength: limit, Body: reader,
	})
	_ = reader.Close()
	transformErr := <-done
	if spoolErr != nil || transformErr != nil {
		if spoolErr == nil {
			_ = s.spool.Remove(artifact.Handle)
		}
		return nil, false, spoolErr, transformErr
	}
	return artifact, false, nil, nil
}

func (s surface) translateManagedBatchInput(ctx context.Context, p *kernel.Pin, route *routing.Route, file *staging.Part, adapter connectors.BatchAdapter) (*staging.Part, batch.Manifest, *fault.Error) {
	var manifest batch.Manifest
	panicFault := fault.ServerError(http.StatusInternalServerError, "internal_error", "The batch file could not be translated.")
	artifact, openFailed, spoolErr, translateErr := s.transformSpool(ctx, file, file.Limit, "application/jsonl", "managed batch translation", panicFault, func(in io.Reader, out *io.PipeWriter) error {
		target := batch.LineTarget{
			Provider: p.Provider, Model: p.Model, Route: route, Adapter: adapter,
			CheckOpenAIEndpoint: func(endpoint, pointer string) *fault.Error {
				return batchEndpointRefusal(p, endpoint, pointer)
			},
		}
		var err error
		manifest, err = batch.TranslateLines(out, in, s.lineDigest, target)
		return err
	})
	if openFailed {
		return nil, batch.Manifest{}, fault.ServerError(http.StatusInternalServerError, "media_content_unavailable", "The uploaded batch file could not be read.")
	}
	if spoolErr != nil || translateErr != nil {
		if failure, ok := errors.AsType[*fault.Error](translateErr); ok {
			return nil, batch.Manifest{}, failure
		}
		return nil, batch.Manifest{}, fault.InvalidRequest("unsupported_parameter", "The batch file could not be translated.", new("file"))
	}
	return &staging.Part{
		Handle: artifact.Handle, Digest: artifact.Digest, Filename: file.Filename,
		ContentType: artifact.ContentType, Size: artifact.ContentLength, Limit: file.Limit,
	}, manifest, nil
}

func (s surface) translatedGeminiResults(ctx context.Context, routeSlug, role string, source *staging.Part, exchange *kernel.PinnedExchange) (*staging.Part, *fault.Error) {
	if role != "output" && role != "error" {
		exchange.Interrupt(kernel.ClassProtocol, false)
		return nil, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The Gemini batch results could not be translated.")
	}
	limit := min(s.kernel.Entry.Config.MaxResponseBytes, source.Limit, batches.MaxBatchBytes)
	artifact, _, spoolErr, translateErr := s.transformSpool(ctx, source, limit, "application/jsonl", "gemini batch results", nil, func(in io.Reader, out *io.PipeWriter) error {
		return batch.TranslateGeminiStream(in, out, routeSlug, role)
	})
	if spoolErr != nil || translateErr != nil {
		err := spoolErr
		if err == nil {
			err = translateErr
		}
		exchange.Interrupt(kernel.ClassProtocol, !errors.Is(err, batch.ErrGeminiBatchFidelity))
		if _, tooLarge := errors.AsType[*staging.TooLargeError](err); tooLarge {
			return nil, fault.ServerError(http.StatusBadGateway, "upstream_response_too_large", "The translated Gemini batch file exceeded the response limit.")
		}
		return nil, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The Gemini batch results could not be translated.")
	}
	return &staging.Part{Handle: artifact.Handle, Digest: artifact.Digest, Filename: source.Filename, ContentType: artifact.ContentType, Size: artifact.ContentLength, Limit: limit}, nil
}
