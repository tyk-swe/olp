package openai

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
)

type upstreamFileKey struct {
	batchUUID  uuid.UUID
	kind       string
	upstreamID string
}

func (s surface) projectFilePage(ctx context.Context, rows []*resources.Resource, contracts map[string]*refs.DurableDocument) ([]json.RawMessage, error) {
	items := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		obj, err := s.fileObjectWithContract(ctx, row, contracts[row.ID])
		if err != nil {
			return nil, err
		}
		items = append(items, obj)
	}
	return items, nil
}

func (s surface) fileObject(ctx context.Context, res *resources.Resource) ([]byte, error) {
	return s.fileObjectWithContract(ctx, res, nil)
}

func (s surface) fileObjectWithContract(ctx context.Context, res *resources.Resource, contract *refs.DurableDocument) ([]byte, error) {
	if res.Kind == resources.KindStrictFile {
		if contract == nil {
			var err error
			_, contract, err = s.kernel.Refs.ReadDurable(ctx, res.Kind, res.APIKeyID, res.ID)
			if err != nil {
				return nil, err
			}
		}
		if len(contract.Result) != 0 {
			return durableProjection(contract.Result, res.ID, nil)
		}
		return json.Marshal(map[string]any{"id": res.ID, "object": "file", "status": res.State})
	}
	adapter, err := batch.ResourceAdapter(res)
	if err != nil {
		return nil, err
	}
	if adapter.Managed() {
		record, err := batch.DecodeFileRecord(res.Metadata)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			ID     string `json:"id"`
			Object string `json:"object"`
			batch.FileObject
		}{ID: res.ID, Object: "file", FileObject: record.ProviderFile})
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(res.Metadata, &meta); err != nil {
		return nil, err
	}
	obj := map[string]json.RawMessage{}
	for _, name := range resources.RetainedFileMetadataFields() {
		if raw, ok := meta[name]; ok {
			obj[name] = raw
		}
	}
	encoded, err := json.Marshal(res.ID)
	if err != nil {
		return nil, err
	}
	obj["id"] = encoded
	if _, ok := obj["object"]; !ok {
		obj["object"] = json.RawMessage(`"file"`)
	}
	if _, ok := obj["created_at"]; !ok {
		at, _ := json.Marshal(res.CreatedAt.Unix())
		obj["created_at"] = at
	}
	if res.State == resources.StateDeleted {
		obj["deleted"] = json.RawMessage(`true`)
	}
	return json.Marshal(obj)
}

func (s surface) projectBatchPage(ctx context.Context, rows []*resources.Resource, contracts map[string]*refs.DurableDocument) ([]json.RawMessage, error) {
	prefetched, err := s.prefetchBatchUpstreamFiles(ctx, rows, contracts)
	if err != nil {
		return nil, err
	}
	items := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		obj, err := s.batchObjectWithState(ctx, row, contracts[row.ID], prefetched)
		if err != nil {
			return nil, err
		}
		items = append(items, obj)
	}
	return items, nil
}

func (s surface) prefetchBatchUpstreamFiles(ctx context.Context, rows []*resources.Resource, contracts map[string]*refs.DurableDocument) (map[upstreamFileKey]*resources.Resource, error) {
	var lookups []resources.UpstreamLookup
	var keys []upstreamFileKey
	seen := make(map[upstreamFileKey]struct{})
	addLookup := func(owner *resources.Resource, kind, upstreamID string, batchID *uuid.UUID, parentID *uuid.UUID) {
		key := upstreamFileKey{batchUUID: owner.UUID, kind: kind, upstreamID: upstreamID}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		identity := owner.NativeIdentity()
		identity.Kind, identity.UpstreamID = kind, upstreamID
		if parentID != nil {
			identity.ParentID = parentID
		}
		lookups = append(lookups, resources.UpstreamLookup{Identity: identity, BatchID: batchID})
		keys = append(keys, key)
	}

	for _, row := range rows {
		if row.Kind == resources.KindStrictBatch {
			contract := contracts[row.ID]
			if contract == nil || len(contract.Result) == 0 {
				continue
			}
			doc, _, err := strictBatchResult(contract.Result, row.UpstreamID)
			if err != nil || !strictBatchInputMatches(doc, contract.Effective) {
				continue
			}
			for _, name := range batchFileFields() {
				if name == "input_file_id" {
					continue
				}
				field, present := doc.Root().Lookup(name)
				if !present || field.Kind() == oif.Null {
					continue
				}
				up, valid := field.Text()
				if !valid || up == "" {
					continue
				}
				addLookup(row, resources.KindStrictFile, up, new(row.UUID), nil)
			}
			continue
		}
		adapter, err := batch.ResourceAdapter(row)
		if err != nil {
			continue
		}
		if adapter == connectors.BatchGeminiManaged {
			record, err := batch.DecodeGeminiRecord(row.Metadata)
			if err != nil || len(record.ProviderBatch) == 0 || record.Status == "" {
				continue
			}
			if wire.BatchStageOf(record.Status) != wire.BatchTerminal {
				continue
			}
			gb, err := upstream.DecodeGeminiBatch(record.ProviderBatch)
			if err != nil || gb.OutputFile == "" {
				continue
			}
			if _, err := gemini.FileID(gb.OutputFile); err != nil {
				continue
			}
			addLookup(row, resources.KindFile, gb.OutputFile+"#output", nil, new(row.UUID))
			addLookup(row, resources.KindFile, gb.OutputFile+"#error", nil, new(row.UUID))
			continue
		}
		record, err := decodeBatchRecord(row)
		if err != nil {
			continue
		}
		if record.OutputFileID != nil && *record.OutputFileID != "" {
			addLookup(row, resources.KindFile, *record.OutputFileID, new(row.UUID), nil)
		}
		if record.ErrorFileID != nil && *record.ErrorFileID != "" {
			addLookup(row, resources.KindFile, *record.ErrorFileID, new(row.UUID), nil)
		}
		if record.LocalInputFileID == "" && record.InputFileID != nil && *record.InputFileID != "" {
			addLookup(row, resources.KindFile, *record.InputFileID, new(row.UUID), nil)
		}
	}

	if len(lookups) == 0 {
		return nil, nil
	}
	found, err := s.store.GetUpstreamBatch(ctx, lookups)
	if err != nil {
		return nil, err
	}
	out := make(map[upstreamFileKey]*resources.Resource, len(keys))
	for i, res := range found {
		if res != nil {
			out[keys[i]] = res
		}
	}
	return out, nil
}

func (s surface) batchObject(ctx context.Context, res *resources.Resource) ([]byte, error) {
	return s.batchObjectWithState(ctx, res, nil, nil)
}

func (s surface) batchObjectWithState(ctx context.Context, res *resources.Resource, contract *refs.DurableDocument, prefetched map[upstreamFileKey]*resources.Resource) ([]byte, error) {
	if res.Kind == resources.KindStrictBatch {
		if contract == nil {
			var err error
			_, contract, err = s.kernel.Refs.ReadDurable(ctx, res.Kind, res.APIKeyID, res.ID)
			if err != nil {
				return nil, resources.ErrContract
			}
		}
		if len(contract.Result) == 0 {
			return nil, resources.ErrContract
		}
		doc, _, err := strictBatchResult(contract.Result, res.UpstreamID)
		if err != nil {
			return nil, err
		}
		if !strictBatchInputMatches(doc, contract.Effective) {
			return nil, resources.ErrContract
		}
		files := map[string]string{}
		for _, name := range batchFileFields() {
			field, present := doc.Root().Lookup(name)
			if !present || field.Kind() == oif.Null {
				continue
			}
			upstream, valid := field.Text()
			if !valid || upstream == "" {
				return nil, resources.ErrContract
			}
			if name == "input_file_id" {
				var source struct {
					InputFileID string `json:"input_file_id"`
				}
				if err := json.Unmarshal(contract.Source, &source); err != nil || source.InputFileID == "" {
					return nil, resources.ErrContract
				}
				files[name] = source.InputFileID
				continue
			}
			mapped, err := s.mapUpstreamFileWithState(ctx, res, contract, upstream, strings.TrimSuffix(name, "_file_id"), prefetched)
			if err != nil {
				return nil, err
			}
			files[name] = mapped.ID
		}
		return durableProjection(contract.Result, res.ID, files)
	}
	adapter, err := batch.ResourceAdapter(res)
	if err != nil {
		return nil, err
	}
	if adapter == connectors.BatchGeminiManaged {
		return s.geminiManagedBatchObjectWithPrefetch(ctx, res, prefetched)
	}
	record, err := decodeBatchRecord(res)
	if err != nil {
		return nil, err
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(res.Metadata, &stored); err != nil {
		return nil, err
	}
	files, err := s.batchFileProjection(ctx, res, record, prefetched)
	if err != nil {
		return nil, err
	}
	obj := maps.Clone(stored)
	maps.DeleteFunc(obj, func(name string, _ json.RawMessage) bool { return slices.Contains(privateBatchFields[:], name) })
	maps.Copy(obj, files)
	obj["id"] = kernel.MustJSON(res.ID)
	if _, ok := obj["object"]; !ok {
		obj["object"] = json.RawMessage(`"batch"`)
	}
	return json.Marshal(obj)
}

var privateBatchFields = [...]string{"upstream_model", "local_input_file_id", "adapter", "manifest", "provider_file", "role"}

type batchRecord struct {
	LocalInputFileID string          `json:"local_input_file_id,omitempty"`
	CompletionWindow string          `json:"completion_window,omitempty"`
	Metadata         json.RawMessage `json:"metadata,omitempty"`
	InputFileID      *string         `json:"input_file_id"`
	OutputFileID     *string         `json:"output_file_id"`
	ErrorFileID      *string         `json:"error_file_id"`
}

func decodeBatchRecord(res *resources.Resource) (batchRecord, error) {
	var record batchRecord
	err := json.Unmarshal(res.Metadata, &record)
	return record, err
}

func (s surface) batchFileProjection(ctx context.Context, res *resources.Resource, record batchRecord, prefetched map[upstreamFileKey]*resources.Resource) (map[string]json.RawMessage, error) {
	upstreamFiles := map[string]*string{"output_file_id": record.OutputFileID, "error_file_id": record.ErrorFileID}
	projected := map[string]json.RawMessage{}
	if record.LocalInputFileID != "" {
		projected["input_file_id"] = kernel.MustJSON(record.LocalInputFileID)
	} else {
		upstreamFiles["input_file_id"] = record.InputFileID
	}
	for name, upstreamID := range upstreamFiles {
		if upstreamID == nil || *upstreamID == "" {
			continue
		}
		mapped, err := s.mapUpstreamFileWithState(ctx, res, nil, *upstreamID, strings.TrimSuffix(name, "_file_id"), prefetched)
		if err != nil {
			return nil, err
		}
		projected[name] = kernel.MustJSON(mapped.ID)
	}
	return projected, nil
}

func resultFileKind(owner *resources.Resource) string {
	if owner.Kind == resources.KindStrictBatch {
		return resources.KindStrictFile
	}
	return resources.KindFile
}

func (s surface) mapUpstreamFileWithState(ctx context.Context, owner *resources.Resource, contract *refs.DurableDocument, upstreamID, role string, prefetched map[upstreamFileKey]*resources.Resource) (*resources.Resource, error) {
	kind := resultFileKind(owner)
	if existing := prefetched[upstreamFileKey{batchUUID: owner.UUID, kind: kind, upstreamID: upstreamID}]; existing != nil {
		return existing, nil
	}
	identity := owner.NativeIdentity()
	identity.Kind, identity.UpstreamID = kind, upstreamID
	if existing, err := s.store.GetBatchFileByUpstream(ctx, identity, owner.UUID); err == nil {
		return existing, nil
	} else if !errors.Is(err, resources.ErrNotFound) {
		return nil, err
	}
	metadata, err := resultFileMetadata(owner, role)
	if err != nil {
		return nil, err
	}
	resource := &resources.Resource{
		Kind:               kind,
		APIKeyID:           owner.APIKeyID,
		RouteSlug:          owner.RouteSlug,
		ProviderID:         owner.ProviderID,
		ProviderRevisionID: owner.ProviderRevisionID,
		RouteRevisionID:    owner.RouteRevisionID,
		TargetID:           owner.TargetID,
		SlotID:             owner.SlotID,
		CredentialID:       owner.CredentialID,
		UpstreamID:         upstreamID,
		ParentID:           new(owner.UUID),
		State:              "processed",
		Metadata:           metadata,
	}
	if kind == resources.KindStrictFile {
		batchContract := contract
		if batchContract == nil {
			var err error
			_, batchContract, err = s.kernel.Refs.ReadDurable(ctx, owner.Kind, owner.APIKeyID, owner.ID)
			if err != nil {
				return nil, err
			}
		}
		version := resources.DurableContractVersion
		resource.ContractVersion = &version
		resource.ExpiresAt = owner.ExpiresAt
		source := kernel.MustJSON(map[string]string{"batch_id": owner.ID, "upstream_file_id": upstreamID})
		payload := kernel.MustJSON(refs.DurableDocument{Version: version, Source: source, Binding: refs.ResourceModel(owner), Serving: batchContract.Serving})
		created, err := s.contracts.PutDurableContract(ctx, resource, payload)
		if err == nil {
			return created, nil
		}
		// Another authorized poll may have installed the same output-file
		// mapping concurrently. A collision owned by someone else still fails.
		if existing, readErr := s.store.GetBatchFileByUpstream(ctx, identity, owner.UUID); readErr == nil {
			return existing, nil
		}
		return nil, err
	}
	created, err := s.store.Put(ctx, resource)
	if err == nil {
		return created, nil
	}
	if existing, readErr := s.store.GetBatchFileByUpstream(ctx, identity, owner.UUID); readErr == nil {
		return existing, nil
	}
	return nil, err
}

func resultFileMetadata(owner *resources.Resource, role string) (json.RawMessage, error) {
	metadata := pinned.DurableMetadata(refs.ResourceModel(owner))
	adapter, err := batch.ResourceAdapter(owner)
	if err != nil {
		return nil, err
	}
	if adapter != connectors.BatchTogether && adapter != connectors.BatchMistral {
		return metadataWithRole(metadata, role)
	}
	return batch.FileMetadata(metadata, nil, adapter, batch.Manifest{}, role)
}

func retainedIdentityMatches(body []byte, expected string, maxBytes int64) bool {
	upstream, valid := refs.NativeResourceID(body, maxBytes)
	return valid && upstream == expected
}

func resourceListError(err error, message string) *fault.Error {
	if errors.Is(err, resources.ErrNotFound) {
		return fault.InvalidRequest("invalid_value", "after must be a gateway identifier of the listed resource kind.", new("after"))
	}
	return fault.ServerError(http.StatusInternalServerError, "internal_error", message)
}

func listBody(items []json.RawMessage, ids []string, hasMore bool) []byte {
	data, _ := json.Marshal(items)
	more, _ := json.Marshal(hasMore)
	body := map[string]json.RawMessage{
		"object":   json.RawMessage(`"list"`),
		"data":     data,
		"has_more": more,
	}
	if len(ids) > 0 {
		body["first_id"], _ = json.Marshal(ids[0])
		body["last_id"], _ = json.Marshal(ids[len(ids)-1])
	}
	out, _ := json.Marshal(body)
	return out
}
