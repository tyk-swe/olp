package openai

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

// A transform starts its output once, with the number of original bytes to
// copy before its first edit. No start means the original spool is reusable.
type startSpool func(int64) *io.PipeWriter

func (s surface) transformSpool(ctx context.Context, source *staging.Part, limit int64, contentType, taskName string, panicErr error, transform func(io.Reader, startSpool) error) (*staging.Artifact, bool, error, error) {
	opened, err := s.openSpool(source.Handle)
	if err != nil {
		return nil, true, err, nil
	}
	defer func() { _ = opened.File.Close() }()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	prefix := make(chan int64, 1)
	go func() {
		defer close(prefix)
		defer panics.Recover(s.kernel.Log, taskName, func(err error) {
			_ = writer.CloseWithError(err)
			if panicErr != nil {
				done <- panicErr
				return
			}
			done <- err
		})
		streamErr := transform(opened.File, func(n int64) *io.PipeWriter {
			prefix <- n
			return writer
		})
		done <- streamErr
		_ = writer.CloseWithError(streamErr)
	}()
	n, started := <-prefix
	if !started {
		_ = reader.Close()
		return nil, false, nil, <-done
	}
	// ReadAt leaves the scanner's position alone, even if it buffered bytes
	// past the first modified line.
	var body io.Reader = reader
	if n > 0 {
		body = io.MultiReader(io.NewSectionReader(opened.File, 0, n), reader)
	}
	artifact, spoolErr := s.spool.Put(ctx, staging.Upload{
		Filename: source.Filename, ContentType: cmp.Or(contentType, source.ContentType, "application/jsonl"), MaximumLength: limit, Body: body,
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

type batchUploadPreparation struct {
	sending          providerUpload
	contract         strictBatchContract
	guardrailSummary *batch.GuardrailSummary
}

func writeJSONLLine(w *bufio.Writer, line []byte) error {
	if _, err := w.Write(line); err != nil {
		return err
	}
	return w.WriteByte('\n')
}

func (s surface) prepareBatchUpload(
	ctx context.Context,
	x *kernel.Run,
	route *routing.Route,
	p *kernel.Pin,
	adapter connectors.BatchAdapter,
	fields uploadFields,
	engine *guardrails.Engine,
	action batch.GuardrailAction,
) (batchUploadPreparation, *fault.Error) {
	strict := x.Plan.Strict()
	needsTranslation := adapter.Managed() || (adapter == connectors.BatchOpenAI && !strict)
	hasGuardrails := engine != nil && engine.HasPhase(guardrail.Input)

	if needsTranslation && adapter != connectors.BatchOpenAI {
		for name := range fields.extra {
			if !isBatchUploadExtraAllowed(name) {
				return batchUploadPreparation{}, fault.InvalidRequest("unsupported_parameter", "Managed batch uploads require purpose=batch and supported options.", new(name))
			}
		}
	}

	var serving oif.ServingIdentity
	if strict {
		template, ok := x.Snapshot().DurableTemplate(route, p.Target.ID)
		if !ok {
			return batchUploadPreparation{}, fault.InvalidRequest("target_capability", "The selected target has no strict batch contract.", nil)
		}
		serving = template.Serving()
	}

	if !hasGuardrails && !needsTranslation && !strict {
		return batchUploadPreparation{
			sending: providerUpload{file: fields.file, purpose: "batch", extra: fields.extra},
		}, nil
	}

	var summary batch.GuardrailSummary
	if hasGuardrails {
		summary = batch.GuardrailSummary{
			Action: action,
			Phase:  guardrail.Input,
		}
	}

	var translator *batch.LineTranslator
	if needsTranslation {
		target := batch.LineTarget{
			Provider: p.Provider, Model: p.Model, Route: route, Adapter: adapter,
			CheckOpenAIEndpoint: func(endpoint, pointer string) *fault.Error {
				return batchEndpointRefusal(p, endpoint, pointer)
			},
		}
		translator = batch.NewLineTranslator(s.batchLineDigest(), target)
	}

	var validator *strictBatchValidator
	if strict {
		validator = newStrictBatchValidator(p.Model, &p.Provider, route)
	}

	var manifest batch.Manifest
	var strictEndpoint string
	var strictItems int

	outContentType := fields.file.ContentType
	panicFault := fault.ServerError(http.StatusInternalServerError, "internal_error", "The batch file could not be scanned by guardrails.")
	if needsTranslation {
		outContentType = "application/jsonl"
		panicFault = fault.ServerError(http.StatusInternalServerError, "internal_error", "The batch file could not be translated.")
	}

	scanOpts := batch.ScanOptions{
		Route:  route.Slug,
		Action: action,
	}

	artifact, openFailed, spoolErr, passErr := s.transformSpool(ctx, fields.file, fields.file.Limit, outContentType, "batch upload pass", panicFault, func(in io.Reader, start startSpool) error {
		reader := bufio.NewReaderSize(in, 64<<10)
		var out *bufio.Writer
		startWriter := func(prefixBytes int64) {
			if out == nil {
				// Managed adapters re-encode every request, so the original
				// prefix holds only blank lines the provider file must omit.
				if adapter.Managed() {
					prefixBytes = 0
				}
				out = bufio.NewWriterSize(start(prefixBytes), 64<<10)
			}
		}

		var totalBytes, lineNumber int64
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			raw, ok, err := batches.ReadBoundedLine(reader)
			if err != nil {
				if errors.Is(err, batches.ErrLineTooLarge) {
					if !hasGuardrails && needsTranslation {
						return batch.BatchLineBoundsError(int(lineNumber + 1))
					}
					if !hasGuardrails && strict {
						return resources.ErrContract
					}
				}
				return err
			}
			if !ok {
				break
			}
			totalBytes += int64(len(raw))
			if hasGuardrails && totalBytes > batches.MaxBatchBytes {
				return batches.ErrBatchTooLarge
			}
			lineNumber++
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				continue
			}
			if hasGuardrails {
				summary.ScannedLines++
			}

			doc, parseErr := s.parseBatchDocument(trimmed, oif.Limits{AllowDuplicateKeys: true, MaxBytes: batches.MaxLineBytes})
			if parseErr != nil || doc.Root().Kind() != oif.Object {
				if hasGuardrails && batch.IsGuardrailParseLimitError(parseErr) && action != batch.GuardrailActionMonitor {
					return guardrails.ErrSurface
				}
				if needsTranslation {
					return batch.BatchLineNotObjectError(int(lineNumber))
				}
				if strict {
					return resources.ErrContract
				}
				if out != nil {
					if err := writeJSONLLine(out, trimmed); err != nil {
						return err
					}
				}
				continue
			}

			lineChanged := false
			if hasGuardrails {
				scanRes, scanErr := batch.ScanDocument(ctx, doc, lineNumber, engine, guardrail.Input, action, scanOpts, &summary)
				if scanErr != nil {
					return scanErr
				}
				if scanRes.Blocked {
					return guardrails.ErrBlocked
				}
				if scanRes.Dropped {
					startWriter(totalBytes - int64(len(raw)))
					continue
				}
				doc = scanRes.Document
				lineChanged = scanRes.Changed
			}

			var encoded []byte
			if needsTranslation {
				var transChanged bool
				encoded, transChanged, err = translator.TranslateDocument(doc, int(lineNumber))
				if err != nil {
					return err
				}
				lineChanged = lineChanged || transChanged
			} else if strict {
				if err := validator.Add(doc); err != nil {
					return err
				}
				encoded = doc.Bytes()
			} else {
				encoded = doc.Bytes()
			}

			if lineChanged {
				startWriter(totalBytes - int64(len(raw)))
			}
			if out != nil {
				if err := writeJSONLLine(out, encoded); err != nil {
					return err
				}
			}
		}

		if hasGuardrails && summary.DroppedLines > 0 && summary.ScannedLines <= summary.DroppedLines {
			return guardrails.ErrBlocked
		}
		if needsTranslation {
			var err error
			manifest, err = translator.Manifest()
			if err != nil {
				return err
			}
		}
		if strict {
			var err error
			strictEndpoint, strictItems, err = validator.Result()
			if err != nil {
				return err
			}
		}
		if out != nil {
			return out.Flush()
		}
		return nil
	})
	if openFailed {
		return batchUploadPreparation{}, fault.ServerError(http.StatusInternalServerError, "media_content_unavailable", "The uploaded batch file could not be read.")
	}
	if errors.Is(passErr, guardrails.ErrBlocked) {
		return batchUploadPreparation{}, fault.Guardrail(guardrails.ErrBlocked)
	}
	if errors.Is(passErr, resources.ErrContract) {
		return batchUploadPreparation{}, fault.InvalidRequest("target_capability", "The batch file has an unqualified item, duplicate identity, or mixed endpoint.", new("file"))
	}
	if spoolErr != nil || passErr != nil {
		if failure, ok := errors.AsType[*fault.Error](passErr); ok {
			return batchUploadPreparation{}, failure
		}
		if hasGuardrails {
			return batchUploadPreparation{}, fault.InvalidRequest("invalid_request", "The batch file could not be scanned by guardrails.", new("file"))
		}
		if strict {
			return batchUploadPreparation{}, fault.InvalidRequest("target_capability", "The batch file has an unqualified item, duplicate identity, or mixed endpoint.", new("file"))
		}
		return batchUploadPreparation{}, fault.InvalidRequest("unsupported_parameter", "The batch file could not be translated.", new("file"))
	}

	resultFile := fields.file
	if artifact != nil {
		if hasGuardrails && summary.DroppedLines > 0 && artifact.ContentLength == 0 {
			_ = s.spool.Remove(artifact.Handle)
			return batchUploadPreparation{}, fault.Guardrail(guardrails.ErrBlocked)
		}
		resultFile = &staging.Part{
			Handle: artifact.Handle, Digest: artifact.Digest, Filename: fields.file.Filename,
			ContentType: artifact.ContentType, Size: artifact.ContentLength, Limit: fields.file.Limit,
		}
	}

	var sending providerUpload
	switch {
	case !needsTranslation:
		sending = providerUpload{file: resultFile, purpose: "batch", extra: fields.extra}
	case adapter == connectors.BatchTogether:
		sending = providerUpload{file: resultFile, purpose: "batch-api", extra: map[string]string{"file_name": fields.file.Filename, "file_type": "jsonl"}, manifest: manifest}
	case adapter != connectors.BatchOpenAI:
		sending = providerUpload{file: resultFile, purpose: "batch", manifest: manifest}
	default:
		sending = providerUpload{file: resultFile, purpose: "batch", extra: fields.extra, manifest: manifest}
	}

	var contract strictBatchContract
	if strict {
		contract = strictBatchContract{serving: serving, endpoint: strictEndpoint, items: strictItems}
	}
	var summaryPtr *batch.GuardrailSummary
	if hasGuardrails {
		summaryPtr = &summary
	}
	return batchUploadPreparation{
		sending:          sending,
		contract:         contract,
		guardrailSummary: summaryPtr,
	}, nil
}

func (s surface) translatedGeminiResults(ctx context.Context, routeSlug, role string, source *staging.Part, exchange *kernel.PinnedExchange) (*staging.Part, *fault.Error) {
	if role != "output" && role != "error" {
		exchange.Interrupt(kernel.ClassProtocol, false)
		return nil, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The Gemini batch results could not be translated.")
	}
	limit := min(s.kernel.Entry.Config.MaxResponseBytes, source.Limit, batches.MaxBatchBytes)
	artifact, _, spoolErr, translateErr := s.transformSpool(ctx, source, limit, "application/jsonl", "gemini batch results", nil, func(in io.Reader, start startSpool) error {
		out := start(0)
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
