package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s surface) listFiles(w http.ResponseWriter, r *http.Request) {
	s.listResources(w, r, resourceListSpec{
		family: wire.File, baseKind: resources.KindFile, strictKind: resources.KindStrictFile,
		noun: "file",
		preCheckOp: func(row *resources.Resource) string {
			operation := pinned.RetainedFileOperation(row)
			if operation == "batch" {
				return ""
			}
			return operation
		},
		projectPage: s.projectFilePage,
	})
}

func (s surface) getFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, _ *routing.Route) *fault.Error {
		return s.getPinnedFile(ctx, w, x, authority, res, p)
	})
}

func (s surface) deleteFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, route *routing.Route) *fault.Error {
		writeDeleted := func(exchanges ...*kernel.PinnedExchange) {
			s.kernel.Settle.WriteStateJSON(w, x, kernel.MustJSON(map[string]any{"id": res.ID, "object": "file", "deleted": true}), exchanges...)
		}
		adapter, e := storedAdapter(res)
		if e != nil {
			return e
		}
		if adapter == connectors.BatchGeminiManaged {
			detached, e := s.detachGeminiResultFile(ctx, res)
			if e != nil {
				return e
			}
			if detached {
				writeDeleted()
				return nil
			}
		} else if res.ParentID != nil {
			if err := s.pinned.RequireBatchEvidenceSettled(ctx, *res.ParentID); err != nil {
				return err
			}
		}
		path, e := providerFilePath(res, adapter)
		if e != nil {
			return e
		}
		endpoint, err := p.Provider.Connector().ResourceURL(p.Model, path, nil)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodDelete, endpoint, nil, "")
		if failure != nil {
			if failure.Status == http.StatusNotFound {
				return s.pinned.ReconcileNotFound(ctx, res.ID, fault.NotFoundError("not_found", "No file with this identifier exists for this key."), fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The missing file state could not be recorded."))
			}
			return kernel.UpstreamError(failure)
		}
		defer func() { _ = resp.Body.Close() }()

		// A successful DELETE status is the operation's terminal contract.
		resp.Exchange.CompleteRetainedControl()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, kernel.ErrorBodyLimit))
		commitCtx, stopCommit := refs.CommitContext(ctx)
		defer stopCommit()
		if err := s.store.Tombstone(commitCtx, res.ID); err != nil {
			return fault.ServerError(http.StatusInternalServerError, "internal_error", "The file mapping could not be deleted.")
		}
		writeDeleted(resp.Exchange)
		return nil
	})
}

type stagedTransform func(context.Context, *staging.Artifact, *kernel.PinnedExchange) (*staging.Artifact, *fault.Error)

func resolveBatchGuardrailAction(r *http.Request, engine *guardrails.Engine, phase guardrail.Phase) (batch.GuardrailAction, *fault.Error) {
	floor := batch.DefaultGuardrailAction(engine, phase)
	if raw := r.Header.Get(batch.HeaderBatchGuardrailAction); raw != "" {
		parsed, ok := batch.ParseGuardrailAction(raw)
		if !ok {
			return "", fault.InvalidRequest("invalid_request", "X-OLP-Batch-Guardrail-Action must be block_batch, drop_line, redact_line, or monitor.", new(batch.HeaderBatchGuardrailAction))
		}
		if parsed.WeakerThan(floor) {
			return "", fault.InvalidRequest("guardrail_action_downgrade_forbidden", "X-OLP-Batch-Guardrail-Action cannot weaken the route guardrail policy floor ("+string(floor)+").", new(batch.HeaderBatchGuardrailAction))
		}
		return parsed, nil
	}
	return floor, nil
}

func (s surface) isBatchOutputFile(ctx context.Context, res *resources.Resource) bool {
	if pinned.RetainedFileOperation(res) != "batch" {
		return false
	}
	if role := storedFileRole(res); role != "" {
		return role == "output"
	}
	// Legacy fallback for batch files persisted before explicit role storage.
	if res.ParentID == nil {
		return false
	}
	switch storedFilePurpose(res) {
	case "batch_error":
		return false
	case "batch_output":
		return true
	}
	if strings.HasSuffix(res.UpstreamID, "#error") {
		return false
	}
	if strings.HasSuffix(res.UpstreamID, "#output") {
		return true
	}
	if s.store != nil {
		parent, err := s.store.GetByUUID(ctx, *res.ParentID, res.APIKeyID)
		if err == nil && parent != nil {
			if match, decided := s.matchLegacyBatchOutput(ctx, parent, res.UpstreamID); decided {
				return match
			}
		}
	}
	return true
}

func (s surface) matchLegacyBatchOutput(ctx context.Context, parent *resources.Resource, upstreamID string) (bool, bool) {
	if parent.Kind == resources.KindStrictBatch {
		if s.kernel.Refs == nil {
			return false, false
		}
		_, contract, err := s.kernel.Refs.ReadDurable(ctx, parent.Kind, parent.APIKeyID, parent.ID)
		if err != nil || contract == nil || len(contract.Result) == 0 {
			return false, false
		}
		var result struct {
			OutputFileID *string `json:"output_file_id"`
			ErrorFileID  *string `json:"error_file_id"`
			InputFileID  *string `json:"input_file_id"`
		}
		if json.Unmarshal(contract.Result, &result) != nil {
			return false, false
		}
		if result.OutputFileID != nil && *result.OutputFileID == upstreamID {
			return true, true
		}
		if (result.ErrorFileID != nil && *result.ErrorFileID == upstreamID) ||
			(result.InputFileID != nil && *result.InputFileID == upstreamID) {
			return false, true
		}
		return false, false
	}
	record, err := decodeBatchRecord(parent)
	if err != nil {
		return false, false
	}
	if record.OutputFileID != nil && *record.OutputFileID == upstreamID {
		return true, true
	}
	if (record.ErrorFileID != nil && *record.ErrorFileID == upstreamID) ||
		(record.InputFileID != nil && *record.InputFileID == upstreamID) {
		return false, true
	}
	return false, false
}

func (s surface) batchOutputGuardrailTransform(routeSlug string, engine *guardrails.Engine, action batch.GuardrailAction, limit int64) stagedTransform {
	return func(tctx context.Context, raw *staging.Artifact, _ *kernel.PinnedExchange) (*staging.Artifact, *fault.Error) {
		part := &staging.Part{
			Handle: raw.Handle, Filename: "file-content", ContentType: raw.ContentType,
			Size: raw.ContentLength, Limit: limit,
		}
		var summary batch.GuardrailSummary
		scanned, openFailed, spoolErr, scanErr := s.transformSpool(tctx, part, part.Limit, raw.ContentType, "batch output guardrail scan", nil, func(in io.Reader, start startSpool) error {
			var err error
			summary, err = batch.ScanJSONLOutput(tctx, in, nil, engine, batch.ScanOptions{
				StartRewrite: func(n int64) io.Writer { return start(n) },
				Route:        routeSlug,
				Action:       action,
			})
			return err
		})
		if openFailed {
			return nil, fault.ServerError(http.StatusInternalServerError, "media_content_unavailable", "The batch output file could not be read.")
		}
		if errors.Is(scanErr, guardrails.ErrBlocked) {
			return nil, fault.Guardrail(guardrails.ErrBlocked)
		}
		if spoolErr != nil || scanErr != nil {
			return nil, fault.ServerError(http.StatusBadGateway, "upstream_error", "The batch output file could not be scanned.")
		}
		if summary.DroppedLines == 0 && summary.RedactedLines == 0 {
			return raw, nil
		}
		return scanned, nil
	}
}

func (s surface) fileContent(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, route *routing.Route) *fault.Error {
		return s.serveFileContent(ctx, w, r, x, authority, res, p, route)
	})
}

func (s surface) serveFileContent(ctx context.Context, w http.ResponseWriter, r *http.Request, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, route *routing.Route) *fault.Error {
	adapter, e := storedAdapter(res)
	if e != nil {
		return e
	}
	engine := x.Snapshot().GuardrailEngine(route.Slug, authority.ID)
	action, e := resolveBatchGuardrailAction(r, engine, guardrail.Output)
	if e != nil {
		return e
	}
	if adapter == connectors.BatchGeminiManaged {
		return s.geminiManagedFileContent(ctx, w, x, res, p, engine, action)
	}
	endpoint, err := p.Provider.Connector().ResourceURL(p.Model, "files/"+url.PathEscape(res.UpstreamID)+"/content", nil)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
	}
	var transform stagedTransform
	if engine != nil && engine.HasPhase(guardrail.Output) && s.isBatchOutputFile(ctx, res) {
		transform = s.batchOutputGuardrailTransform(route.Slug, engine, action, s.kernel.Entry.Config.MaxResponseBytes)
	}
	return s.pinned.FetchAndDeliverStaged(ctx, w, x, p, endpoint, resourcehttp.StagedDownload{
		Spool:              s.spool,
		Filename:           "file-content",
		DefaultContentType: "application/octet-stream",
		Label:              "file",
		Transform:          transform,
		NotFound: func() *fault.Error {
			return fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
		},
		ExtraHeaders: func(h http.Header, artifact *staging.Artifact) {
			if res.Kind == resources.KindStrictFile {
				h.Set("X-OLP-Content-SHA256", artifact.Digest)
			}
		},
	})
}

func (s surface) fileCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op func(context.Context, *kernel.Run, keyauthority.Authority, *resources.Resource, *kernel.Pin, *routing.Route) *fault.Error) {
	s.serveDurableResource(w, r, wire.File, resources.KindFile, resources.KindStrictFile, "file", use, func(ctx context.Context, x *kernel.Run, key keyauthority.Authority, resource *resources.Resource) (resourcehttp.ResourceTarget, bool, *fault.Error) {
		operation := pinned.RetainedFileOperation(resource)
		if operation == "batch" {
			return resourcehttp.ResourceTarget{}, false, nil
		}
		if !key.Policy.AllowProviderState {
			return resourcehttp.ResourceTarget{}, true, refs.ProviderStateForbidden()
		}
		if refs.RetainedUnsettled(resource.State) {
			return resourcehttp.ResourceTarget{}, true, fault.ServerError(http.StatusConflict, "submission_unknown", "The file upload has no reconciled native identity yet.")
		}
		x.Bindings.HousekeepingOperation(operation)
		pin, route, err := s.kernel.Retained.ResolveResource(ctx, x, key, resource, operation, use)
		return resourcehttp.ResourceTarget{Resource: resource, Pin: pin, Route: route, Retained: true}, true, err
	}, op)
}

func (s surface) detachGeminiResultFile(ctx context.Context, res *resources.Resource) (bool, *fault.Error) {
	record, err := batch.DecodeFileRecord(res.Metadata)
	if err != nil {
		return false, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The Gemini file mapping is malformed.")
	}
	if record.Role != "output" && record.Role != "error" {
		return false, nil
	}
	name := cmp.Or(record.ResponsesFile, res.UpstreamID)
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	detached, err := s.gemini.DetachGeminiResultView(commitCtx, res, name)
	if errors.Is(err, resources.ErrNotFound) {
		return false, fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
	}
	if err != nil {
		return false, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The result file dependencies could not be read.")
	}
	if detached {
		return true, nil
	}
	pending, err := s.batches.GeminiResultPending(ctx, res, name)
	if err != nil {
		return false, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The result file dependencies could not be read.")
	}
	if pending {
		return false, fault.ServerError(http.StatusConflict, "batch_settlement_pending", "The result file is still needed for settlement; retry after settlement closes.")
	}
	return false, nil
}

func uploadedFileMetadata(metadata json.RawMessage, body []byte, adapter connectors.BatchAdapter, manifest batch.Manifest, guardrailSummary *batch.GuardrailSummary) (json.RawMessage, error) {
	var encoded json.RawMessage
	var err error
	switch {
	case adapter.Managed():
		encoded, err = batch.FileMetadata(metadata, body, adapter, manifest, "input")
	case manifest.Adapter == connectors.BatchOpenAI:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(metadata, &fields); err != nil {
			return nil, err
		}
		if fields == nil {
			fields = map[string]json.RawMessage{}
		}
		fields["batch_manifest"] = kernel.MustJSON(manifest)
		fields["role"] = json.RawMessage(`"input"`)
		encoded, err = json.Marshal(fields)
	default:
		encoded, err = metadataWithRole(metadata, "input")
	}
	if err != nil || guardrailSummary == nil {
		return encoded, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil || fields == nil {
		return encoded, nil
	}
	fields["guardrail_summary"] = kernel.MustJSON(guardrailSummary)
	encoded, err = json.Marshal(fields)
	if err != nil || resources.MetadataFits(encoded) {
		return encoded, err
	}
	// Sample triggers carry caller-chosen custom IDs; the counts must still fit.
	counts := *guardrailSummary
	counts.SampleTriggers = nil
	fields["guardrail_summary"] = kernel.MustJSON(counts)
	return json.Marshal(fields)
}
