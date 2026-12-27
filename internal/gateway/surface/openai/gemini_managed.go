package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	managedbatch "github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
)

func (s surface) mapGeminiManagedResultFiles(ctx context.Context, owner *resources.Resource, fileName string) (*resources.Resource, *resources.Resource, error) {
	fileID, err := gemini.FileID(fileName)
	if err != nil {
		return nil, nil, managedbatch.ErrGeminiBatchFidelity
	}
	batch, err := managedbatch.DecodeGeminiRecord(owner.Metadata)
	if err != nil {
		return nil, nil, err
	}
	view := func(role string) *resources.Resource {
		metadata := managedbatch.FileRecord{
			Manifest: batch.Manifest.WithAdapter(connectors.BatchGeminiManaged), UpstreamModel: refs.ResourceModel(owner), Role: role,
			ResponsesFile: fileName, CompletionWindow: batch.CompletionWindow,
			ProviderFile: managedbatch.FileObject{Filename: new(fileID + ".jsonl"), Purpose: new("batch")},
		}
		return &resources.Resource{
			Kind: resources.KindFile, APIKeyID: owner.APIKeyID, RouteSlug: owner.RouteSlug,
			ProviderID: owner.ProviderID, ProviderRevisionID: owner.ProviderRevisionID, RouteRevisionID: owner.RouteRevisionID,
			TargetID: owner.TargetID, SlotID: owner.SlotID, CredentialID: owner.CredentialID,
			ParentID:   new(owner.UUID),
			UpstreamID: fileName + "#" + role, State: "processed", Metadata: kernel.MustJSON(metadata),
		}
	}
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	return s.gemini.EnsureGeminiResultViews(commitCtx, fileName, view("output"), view("error"))
}

func geminiManagedFileName(resource *resources.Resource) (string, error) {
	record, err := managedbatch.DecodeFileRecord(resource.Metadata)
	if err != nil {
		return "", err
	}
	return cmp.Or(record.ResponsesFile, resource.UpstreamID), nil
}

func managedGeminiFilePath(res *resources.Resource) (string, error) {
	name, err := geminiManagedFileName(res)
	if err != nil {
		return "", err
	}
	id, err := gemini.FileID(name)
	if err != nil {
		return "", err
	}
	return "files/" + url.PathEscape(id), nil
}

func (s surface) geminiManagedBatchObjectWithPrefetch(ctx context.Context, resource *resources.Resource, prefetched map[upstreamFileKey]*resources.Resource) ([]byte, error) {
	record, err := managedbatch.DecodeGeminiRecord(resource.Metadata)
	if err != nil || len(record.ProviderBatch) == 0 {
		return nil, managedbatch.ErrGeminiBatchFidelity
	}
	if record.Status == "" {
		return nil, managedbatch.ErrGeminiManagedBatchState
	}
	object := map[string]any{
		"id": resource.ID, "object": "batch", "endpoint": record.Endpoint,
		"input_file_id": record.LocalInputFileID, "completion_window": "24h", "status": record.Status,
	}
	if record.CreatedAt != nil {
		object["created_at"] = *record.CreatedAt
	}
	if record.CompletedAt != nil {
		object["completed_at"] = *record.CompletedAt
	}
	if record.RequestCounts != nil {
		object["request_counts"] = record.RequestCounts
	}
	if len(record.ClientMetadata) > 0 {
		object["metadata"] = record.ClientMetadata
	}
	if wire.BatchStageOf(record.Status) == wire.BatchTerminal {
		batch, err := upstream.DecodeGeminiBatch(record.ProviderBatch)
		if err != nil {
			return nil, managedbatch.ErrGeminiBatchFidelity
		}
		if batch.OutputFile != "" {
			outputFile := prefetched[upstreamFileKey{batchUUID: resource.UUID, kind: resources.KindFile, upstreamID: batch.OutputFile + "#output"}]
			errorFile := prefetched[upstreamFileKey{batchUUID: resource.UUID, kind: resources.KindFile, upstreamID: batch.OutputFile + "#error"}]
			if outputFile == nil || errorFile == nil {
				outputFile, errorFile, err = s.mapGeminiManagedResultFiles(ctx, resource, batch.OutputFile)
				if err != nil {
					return nil, err
				}
			}
			object["output_file_id"], object["error_file_id"] = outputFile.ID, errorFile.ID
		}
	}
	return json.Marshal(object)
}

func (s surface) geminiManagedFileContent(ctx context.Context, w http.ResponseWriter, x *kernel.Run, resource *resources.Resource, p *kernel.Pin, engine *guardrails.Engine, action managedbatch.GuardrailAction) *fault.Error {
	record, err := managedbatch.DecodeFileRecord(resource.Metadata)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The Gemini file mapping is malformed.")
	}
	fileID, err := gemini.FileID(cmp.Or(record.ResponsesFile, resource.UpstreamID))
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The Gemini file mapping is malformed.")
	}
	generation, err := transport.Endpoints().URL(p.Provider.Connector(), wire.Gemini, p.Model, false)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The Gemini download address could not be resolved.")
	}
	endpoint, err := gemini.DownloadURL(generation, fileID)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The Gemini download address could not be resolved.")
	}
	x.Bindings.PinnedBinary = true
	limit := min(s.kernel.Entry.Config.MaxResponseBytes, batches.MaxBatchBytes)
	var outputGuardrail stagedTransform
	if record.Role == "output" && engine != nil && engine.HasPhase(guardrail.Output) {
		outputGuardrail = s.batchOutputGuardrailTransform(resource.RouteSlug, engine, action, limit)
	}
	return s.pinned.FetchAndDeliverStaged(ctx, w, x, p, endpoint, resourcehttp.StagedDownload{
		Spool:              s.spool,
		Filename:           "gemini-managed-results",
		DefaultContentType: "application/jsonl",
		MaxBytes:           limit,
		Label:              "Gemini file",
		Transform:          s.geminiManagedTransform(resource.RouteSlug, record.Role, limit, outputGuardrail),
	})
}

func (s surface) geminiManagedTransform(routeSlug, role string, limit int64, outputGuardrail stagedTransform) stagedTransform {
	if role == "input" {
		return nil
	}
	return func(ctx context.Context, raw *staging.Artifact, exchange *kernel.PinnedExchange) (*staging.Artifact, *fault.Error) {
		staged := &staging.Part{
			Handle: raw.Handle, Filename: "gemini-managed-results",
			ContentType: raw.ContentType, Size: raw.ContentLength, Limit: limit,
		}
		translated, e := s.translatedGeminiResults(ctx, routeSlug, role, staged, exchange)
		if e != nil {
			return nil, e
		}
		artifact := &staging.Artifact{Handle: translated.Handle, Digest: translated.Digest, ContentType: "application/jsonl", ContentLength: translated.Size}
		if outputGuardrail == nil {
			return artifact, nil
		}
		scanned, e := outputGuardrail(ctx, artifact, exchange)
		if e != nil {
			_ = s.spool.Remove(artifact.Handle)
			return nil, e
		}
		if scanned != nil && scanned.Handle != artifact.Handle {
			_ = s.spool.Remove(artifact.Handle)
		}
		return scanned, nil
	}
}
