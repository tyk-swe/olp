package refs

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/resources"
)

type DurableDocument struct {
	Version   string              `json:"version"`
	Source    []byte              `json:"source"`
	Effective []byte              `json:"effective,omitempty"`
	Result    []byte              `json:"result,omitempty"`
	Binding   string              `json:"binding"`
	Serving   oif.ServingIdentity `json:"serving"`
	Asset     *DurableAsset       `json:"asset,omitempty"`
}

type DurableAsset struct {
	SHA256      string `json:"sha256"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Endpoint    string `json:"endpoint"`
	Size        int64  `json:"size"`
	ItemCount   int    `json:"item_count"`
}

func DurableKind(prefix string, id string) string {
	if strings.HasPrefix(id, "strict_"+prefix+"_") {
		return "strict_" + prefix
	}
	return prefix
}

func validDurableDocument(doc DurableDocument, r *resources.Resource) bool {
	if doc.Version != resources.DurableContractVersion || doc.Binding == "" || doc.Binding != ResourceModel(r) || doc.Serving.ProviderID != r.ProviderID || doc.Serving.RevisionID != r.ProviderRevisionID || doc.Serving.Model != doc.Binding || len(doc.Source) == 0 {
		return false
	}
	if _, err := oif.ParseJSON(doc.Source, oif.Limits{AllowDuplicateKeys: true, MaxBytes: resources.MaxContinuationBytes}); err != nil {
		return false
	}
	if len(doc.Effective) > 0 {
		if _, err := oif.ParseJSON(doc.Effective, oif.Limits{AllowDuplicateKeys: true, MaxBytes: resources.MaxContinuationBytes}); err != nil {
			return false
		}
	}
	if len(doc.Result) > 0 {
		if _, err := oif.ParseJSON(doc.Result, oif.Limits{AllowDuplicateKeys: true, MaxBytes: resources.MaxContinuationBytes}); err != nil {
			return false
		}
	}
	return true
}

func (s *Service) ReadDurable(ctx context.Context, kind, owner, id string) (*resources.Resource, *DurableDocument, error) {
	if kind != resources.KindStrictBatch && kind != resources.KindStrictFile {
		r, err := s.store.Get(ctx, kind, owner, id)
		return r, nil, err
	}
	r, payload, err := s.contracts.ReadDurableContract(ctx, kind, owner, id)
	if err != nil {
		return nil, nil, err
	}
	var doc DurableDocument
	if json.Unmarshal(payload, &doc) != nil || !validDurableDocument(doc, r) {
		return nil, nil, resources.ErrContract
	}
	return r, &doc, nil
}

type DurableRead struct {
	Resource *resources.Resource
	Document *DurableDocument
	Err      error
}

func (s *Service) ReadDurableBatch(ctx context.Context, kind, owner string, ids []string) (map[string]DurableRead, error) {
	out := make(map[string]DurableRead, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	if kind != resources.KindStrictBatch && kind != resources.KindStrictFile {
		return nil, resources.ErrContract
	}
	sealed, err := s.contracts.ReadDurableContracts(ctx, kind, owner, ids)
	if err != nil {
		return nil, err
	}
	for id, item := range sealed {
		if item.Err != nil {
			out[id] = DurableRead{Err: item.Err}
			continue
		}
		var doc DurableDocument
		if json.Unmarshal(item.Payload, &doc) != nil || !validDurableDocument(doc, item.Resource) {
			out[id] = DurableRead{Err: resources.ErrContract}
			continue
		}
		out[id] = DurableRead{Resource: item.Resource, Document: &doc}
	}
	return out, nil
}
