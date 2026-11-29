package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/catalog"
	"github.com/tyk-swe/olp/internal/connectors/providerconfig"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/routing"
)

func canonicalModel(metadata json.RawMessage) (string, error) {
	if len(bytes.TrimSpace(metadata)) == 0 {
		return "", nil
	}
	var facts struct {
		CanonicalModel string `json:"canonical_model"`
	}
	if err := json.Unmarshal(metadata, &facts); err != nil {
		return "", err
	}
	return facts.CanonicalModel, nil
}

type catalogSuggestion struct {
	ModelID       string                 `json:"model_id"`
	UpstreamModel string                 `json:"upstream_model"`
	CatalogModel  string                 `json:"catalog_model"`
	MatchedBy     string                 `json:"matched_by"`
	Facts         routing.ModelMetadata  `json:"facts"`
	Changes       []string               `json:"changes"`
	Capabilities  catalog.Capabilities   `json:"capabilities"`
	Lifecycle     *catalog.LifecycleView `json:"lifecycle"`
	Conflict      *string                `json:"conflict"`
}

// Deployment, region, quantization and privacy declarations describe the
// operator's account and are never taken from the catalog.
func catalogFacts(signed *catalog.Signed, m *catalog.Model) routing.ModelMetadata {
	facts := routing.ModelMetadata{InputModalities: m.InputModalities, OutputModalities: m.OutputModalities, ContextLength: m.ContextLength, MaxOutputTokens: m.MaxOutputTokens, SupportedParameters: m.SupportedParameters,
		Source: new(signed.Source()), ObservedAt: new(m.Provenance.ObservedAt)}
	if m.CanonicalModel != "" {
		facts.CanonicalModel = new(m.CanonicalModel)
	}
	return facts
}

func applyCatalogFacts(stored json.RawMessage, facts routing.ModelMetadata) (json.RawMessage, []string, error) {
	current, err := connection.ModelFacts(stored)
	if err != nil {
		return nil, nil, err
	}
	proposed := map[string]json.RawMessage{}
	encoded, err := json.Marshal(facts)
	if err != nil {
		return nil, nil, err
	}
	if err = json.Unmarshal(encoded, &proposed); err != nil {
		return nil, nil, err
	}
	changes := []string{}
	for _, name := range slices.Sorted(maps.Keys(proposed)) {
		value := proposed[name]
		if string(value) == "null" {
			continue
		}
		if name != "source" && name != "observed_at" && !sameFact(current[name], value) {
			changes = append(changes, name)
		}
		current[name] = value
	}
	merged, err := json.Marshal(current)
	if err != nil {
		return nil, nil, err
	}
	return merged, changes, connection.ValidateMetadata(merged)
}

func sameFact(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// Overwriting the source of a privacy declaration would make the catalog look
// like its evidence.
func privacyEvidence(stored json.RawMessage) (bool, error) {
	if len(bytes.TrimSpace(stored)) == 0 {
		return false, nil
	}
	var facts routing.ModelMetadata
	if err := json.Unmarshal(stored, &facts); err != nil {
		return false, err
	}
	return facts.DataCollection != nil || facts.ZeroDataRetention != nil, nil
}

func suggestionsFor(signed *catalog.Signed, cfg connection.Configuration, models []storedModel) ([]catalogSuggestion, error) {
	vendorID := providerconfig.Value(cfg.Options.VendorID)
	out := []catalogSuggestion{}
	for _, model := range models {
		stored := cfg.Options.Models[model.UpstreamModel]
		canonical, err := canonicalModel(stored)
		if err != nil {
			return nil, err
		}
		match, matchedBy, ok := signed.Lookup(vendorID, model.UpstreamModel, canonical)
		if !ok {
			continue
		}
		facts := catalogFacts(signed, match)
		_, changes, err := applyCatalogFacts(stored, facts)
		if err != nil {
			return nil, err
		}
		hasPrivacy, err := privacyEvidence(stored)
		if err != nil {
			return nil, err
		}
		var conflict *string
		if hasPrivacy {
			conflict = new("privacy_evidence")
		}
		out = append(out, catalogSuggestion{
			ModelID: model.ID, UpstreamModel: model.UpstreamModel, CatalogModel: match.ID, MatchedBy: string(matchedBy),
			Facts: facts, Changes: changes, Capabilities: match.Capabilities, Lifecycle: match.Lifecycle.View(), Conflict: conflict,
		})
	}
	return out, nil
}

type catalogSuggestionsReply struct {
	Catalog  catalog.Summary     `json:"catalog"`
	VendorID string              `json:"vendor_id"`
	Items    []catalogSuggestion `json:"items"`
}

func (s *modelService) catalogSuggestions(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if s.catalog == nil {
		return httpkit.Reply{}, problem.Fail(503, "reference_catalog_unavailable", "This process holds no verified reference catalog.")
	}
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	current, err := visibleProvider(r.Context(), s.access.Pool, p, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	models, err := loadModels(r.Context(), s.access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := suggestionsFor(s.catalog, current.Connection.Document(), models)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(catalogSuggestionsReply{
		Catalog:  s.catalog.Summary(),
		VendorID: providerconfig.Value(current.Connection.Document().Options.VendorID),
		Items:    items,
	}), nil
}

type acceptCatalogRequest struct {
	CatalogSHA256  string   `json:"catalog_sha256"`
	UpstreamModels []string `json:"upstream_models"`
}

// The caller names the catalog it reviewed, so an upgrade between review and
// acceptance cannot store facts nobody saw.
func (s *modelService) acceptCatalogSuggestions(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input acceptCatalogRequest
	if err := httpwire.DecodeUnique(r, &input, 1<<20); err != nil {
		return httpkit.Reply{}, err
	}
	if s.catalog == nil {
		return httpkit.Reply{}, problem.Fail(503, "reference_catalog_unavailable", "This process holds no verified reference catalog.")
	}
	if len(input.UpstreamModels) == 0 || len(input.UpstreamModels) > 2000 {
		return httpkit.Reply{}, problem.Invalid("upstream_models", "Name 1–2000 models to accept catalog facts for.")
	}
	return providerMutation(s.access, r, "provider.catalog_facts.accept", input, func(ctx context.Context, tx pgx.Tx, _ authz.Principal, current *record) (httpkit.Reply, error) {
		if err := s.acceptCatalogFacts(ctx, tx, current, input); err != nil {
			return httpkit.Reply{}, err
		}
		return s.drafts.detailReply(ctx, tx, current.ID)
	})
}

func (s *modelService) acceptCatalogFacts(ctx context.Context, tx pgx.Tx, current *record, input acceptCatalogRequest) error {
	if input.CatalogSHA256 != s.catalog.SHA256 {
		return problem.Fail(409, "catalog_changed", "The reference catalog changed since these suggestions were reviewed; review them again.")
	}
	models, err := loadModels(ctx, tx, current.ID)
	if err != nil {
		return err
	}
	suggestions, err := suggestionsFor(s.catalog, current.Connection.Document(), models)
	if err != nil {
		return err
	}
	byModel := make(map[string]*catalogSuggestion, len(suggestions))
	for i := range suggestions {
		if _, seen := byModel[suggestions[i].UpstreamModel]; !seen {
			byModel[suggestions[i].UpstreamModel] = &suggestions[i]
		}
	}
	next := current.Connection.Document()
	next.Options.Models = maps.Clone(next.Options.Models)
	for _, name := range input.UpstreamModels {
		suggestion := byModel[name]
		switch {
		case suggestion == nil:
			return problem.Fail(422, "catalog_model_unmatched", "The reference catalog has no facts for "+name+".")
		case suggestion.Conflict != nil:
			return problem.Fail(422, "privacy_evidence", "The facts of "+name+" attest a privacy declaration; keep them and edit the model's facts instead.")
		}
		merged, _, err := applyCatalogFacts(next.Options.Models[name], suggestion.Facts)
		if err != nil {
			return err
		}
		next.Options.Models[name] = merged
	}
	prepared, err := connection.Prepare(ctx, s.drafts.connectionPolicy(tx), next)
	if err != nil {
		return err
	}
	_, err = s.drafts.storeDraftConfiguration(ctx, tx, current.ID, current.Name, prepared)
	return err
}
