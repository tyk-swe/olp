package openai

import (
	"encoding/json"
	"maps"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func retainedFileMetadata(body []byte, model string) (json.RawMessage, string, *time.Time) {
	meta := map[string]json.RawMessage{}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) == nil {
		for _, name := range resources.RetainedFileMetadataFields() {
			if raw, ok := obj[name]; ok {
				meta[name] = raw
			}
		}
	}
	if model != "" {
		encoded, _ := json.Marshal(model)
		meta["upstream_model"] = encoded
	}
	encoded, _ := json.Marshal(meta)
	return encoded, retainedFileState(meta), retainedFileExpiry(meta)
}

func retainedFileState(meta map[string]json.RawMessage) string {
	var status string
	if raw, ok := meta["status"]; ok && json.Unmarshal(raw, &status) == nil && status != "" {
		return status
	}
	return "uploaded"
}

func retainedFileExpiry(meta map[string]json.RawMessage) *time.Time {
	var seconds int64
	raw, ok := meta["expires_at"]
	if !ok || json.Unmarshal(raw, &seconds) != nil || seconds <= 0 {
		return nil
	}
	return new(time.Unix(seconds, 0).UTC())
}

type refreshedFile struct {
	Metadata json.RawMessage
	State    string
	Expires  *time.Time
}

func storedFileRole(res *resources.Resource) string {
	var meta struct {
		Role string `json:"role"`
	}
	if res != nil && json.Unmarshal(res.Metadata, &meta) == nil {
		return meta.Role
	}
	return ""
}

func storedFilePurpose(res *resources.Resource) string {
	var meta struct {
		Purpose string `json:"purpose"`
	}
	if res != nil && json.Unmarshal(res.Metadata, &meta) == nil {
		return meta.Purpose
	}
	return ""
}

func metadataWithRole(metadata json.RawMessage, role string) (json.RawMessage, error) {
	if role == "" {
		return metadata, nil
	}
	var fields map[string]json.RawMessage
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &fields); err != nil {
			return nil, err
		}
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	encoded, err := json.Marshal(role)
	if err != nil {
		return nil, err
	}
	fields["role"] = encoded
	return json.Marshal(fields)
}

func refreshedFileMetadata(res *resources.Resource, body []byte, adapter connectors.BatchAdapter) (refreshedFile, error) {
	metadata, state, expires := retainedFileMetadata(body, refs.ResourceModel(res))
	if res.Kind == resources.KindStrictFile {
		refreshed, err := metadataWithRole(metadata, storedFileRole(res))
		if err != nil {
			return refreshedFile{}, err
		}
		return refreshedFile{Metadata: refreshed, State: state, Expires: expires}, nil
	}
	refreshed, err := refreshedProviderMetadata(res, body, metadata, adapter)
	if err != nil {
		return refreshedFile{}, err
	}
	return refreshedFile{Metadata: refreshed, State: state, Expires: expires}, nil
}

func refreshedProviderMetadata(res *resources.Resource, body []byte, metadata json.RawMessage, adapter connectors.BatchAdapter) (json.RawMessage, error) {
	var prior struct {
		Role          string          `json:"role"`
		BatchManifest json.RawMessage `json:"batch_manifest,omitempty"`
		FileOperation json.RawMessage `json:"file_operation,omitempty"`
	}
	if err := json.Unmarshal(res.Metadata, &prior); err != nil {
		return nil, err
	}
	base := metadata
	if adapter.Managed() {
		managed, err := batch.FileMetadata(res.Metadata, body, adapter, batch.Manifest{}, prior.Role)
		if err != nil {
			return nil, err
		}
		base = managed
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(base, &fields); err != nil {
		return nil, err
	}
	retained := map[string]json.RawMessage{"batch_manifest": prior.BatchManifest, "file_operation": prior.FileOperation}
	if prior.Role != "" {
		retained["role"], _ = json.Marshal(prior.Role)
	}
	maps.DeleteFunc(retained, func(_ string, value json.RawMessage) bool { return len(value) == 0 })
	maps.Copy(fields, retained)
	return json.Marshal(fields)
}
