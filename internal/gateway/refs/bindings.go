package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type GenerationRequest struct {
	Parsed             *wire.Request
	KeyID              string
	AllowProviderState bool
	Pin                *resources.Resource
	Serving            *oif.ServingIdentity
}

type GenerationTarget struct {
	Provider    routing.Provider
	Model       string
	PublicModel string
	BudgetError *fault.Error
}

type Bindings struct {
	Parsed       *wire.Request
	Pin          *resources.Resource
	Serving      *oif.ServingIdentity
	Slot         string
	Model        string
	CacheInput   int64
	Conversation bool
	OpaqueInput  bool
	resolved     map[string]string
	bound        map[string]*resources.Resource
}

func (b *Bindings) Resolved() map[string]string {
	if b == nil {
		return nil
	}
	return b.resolved
}

func sameGenerationAffinity(a, b *resources.Resource) bool {
	return a != nil && b != nil && a.APIKeyID == b.APIKeyID && a.RouteSlug == b.RouteSlug && a.RouteRevisionID == b.RouteRevisionID && SamePin(a, b) && strings.TrimPrefix(ResourceModel(a), "models/") == strings.TrimPrefix(ResourceModel(b), "models/")
}

func (s *Service) Bind(ctx context.Context, req GenerationRequest, authorize func(context.Context, *resources.Resource, *DurableDocument) (GenerationTarget, *fault.Error)) (*Bindings, *fault.Error) {
	parsed := req.Parsed
	positions, err := InRequest(parsed.OIF().Document(), parsed.Family, req.AllowProviderState)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_resource_reference", err.Error(), nil)
	}
	if len(positions) == 0 && PreviousResponse(req.Pin) == nil {
		return nil, nil
	}
	if s.store == nil && s.getManyFn == nil {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider resource authority is unavailable.")
	}
	if len(positions) > 0 && !req.AllowProviderState {
		return nil, ProviderStateForbidden()
	}
	bindings := &Bindings{Pin: req.Pin, Serving: req.Serving, resolved: map[string]string{}, bound: map[string]*resources.Resource{}}
	if prior := PreviousResponse(req.Pin); prior != nil {
		target, failure := authorize(ctx, prior, nil)
		if failure != nil {
			return nil, failure
		}
		if cmp.Or(target.PublicModel, prior.RouteSlug) != parsed.Route {
			return nil, previousModelMismatch()
		}
		if failure := bindings.bind(prior.Kind, "/previous_response_id", prior, target); failure != nil {
			return nil, failure
		}
	}
	preloaded := s.prefetchReferences(ctx, positions, req.KeyID)
	changes := make([]oif.Change, 0, len(positions))
	for _, ref := range positions {
		item := preloaded[refLookupKey{kind: ref.Kind, id: ref.ID}]
		resource, durable, err := item.resource, item.durable, item.err
		if err != nil || resource == nil || resource.RouteSlug != parsed.Route || RetainedUnsettled(resource.State) || resource.State == resources.StateDeleted || resource.ExpiresAt != nil && !resource.ExpiresAt.After(s.now()) {
			return nil, fault.InvalidRequest("invalid_resource_reference", "The resource is unavailable to this key and model.", &ref.Pointer)
		}
		if ref.Kind != resources.KindFile && (resource.ContractVersion == nil || *resource.ContractVersion != retained.Revision) {
			return nil, fault.InvalidRequest("resource_affinity", "The resource has no compatible native reference contract.", &ref.Pointer)
		}
		target, failure := authorize(ctx, resource, durable)
		if failure != nil || bindings.Pin != nil && !sameGenerationAffinity(bindings.Pin, resource) {
			return nil, fault.InvalidRequest("resource_affinity", "Generation references must share one authorized model, connection and credential.", &ref.Pointer)
		}
		if failure := bindings.bind(ref.Kind, ref.Pointer, resource, target); failure != nil {
			return nil, failure
		}
		changes = append(changes, oif.Change{Pointer: ref.Pointer, Value: QuotedResponseID(resource.UpstreamID), Origin: oif.ResourceBinding, Reason: "verified generation resource authority"})
	}
	next, err := parsed.WithResourceBindings(changes...)
	if err != nil {
		return nil, fault.Request(err)
	}
	bindings.Parsed = next
	return bindings, nil
}

type refLookupKey struct {
	kind string
	id   string
}

type prefetchedRef struct {
	resource *resources.Resource
	durable  *DurableDocument
	err      error
}

func (s *Service) getMany(ctx context.Context, key string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
	if s.getManyFn != nil {
		return s.getManyFn(ctx, key, lookups)
	}
	return s.store.GetMany(ctx, key, lookups)
}

func (s *Service) readDurableBatch(ctx context.Context, kind, owner string, ids []string) (map[string]DurableRead, error) {
	if s.readDurableBatchFn != nil {
		return s.readDurableBatchFn(ctx, kind, owner, ids)
	}
	return s.ReadDurableBatch(ctx, kind, owner, ids)
}

func (s *Service) prefetchReferences(ctx context.Context, positions []Reference, key string) map[refLookupKey]prefetchedRef {
	preloaded := make(map[refLookupKey]prefetchedRef, len(positions))
	if len(positions) == 0 {
		return preloaded
	}
	seen := make(map[refLookupKey]struct{}, len(positions))
	var standardKeys []refLookupKey
	var standardLookups []resources.LocalLookup
	var strictFileKeys []refLookupKey
	var strictFileIDs []string
	for _, ref := range positions {
		k := refLookupKey{kind: ref.Kind, id: ref.ID}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		if ref.Kind == resources.KindFile && DurableKind(ref.Kind, ref.ID) == resources.KindStrictFile {
			strictFileKeys = append(strictFileKeys, k)
			strictFileIDs = append(strictFileIDs, ref.ID)
			continue
		}
		localID := ref.ID
		if ref.Kind == "context_cache" {
			localID = strings.TrimPrefix(ref.ID, "cachedContents/")
		}
		standardKeys = append(standardKeys, k)
		standardLookups = append(standardLookups, resources.LocalLookup{Kind: ref.Kind, LocalID: localID})
	}
	if len(standardLookups) > 0 {
		found, errs, batchErr := s.getMany(ctx, key, standardLookups)
		if batchErr != nil {
			for _, k := range standardKeys {
				preloaded[k] = prefetchedRef{err: batchErr}
			}
		} else {
			for i, k := range standardKeys {
				preloaded[k] = prefetchedRef{resource: found[i], err: errs[i]}
			}
		}
	}
	if len(strictFileIDs) > 0 {
		reads, batchErr := s.readDurableBatch(ctx, resources.KindStrictFile, key, strictFileIDs)
		if batchErr != nil {
			for _, k := range strictFileKeys {
				preloaded[k] = prefetchedRef{err: batchErr}
			}
		} else {
			for _, k := range strictFileKeys {
				item, ok := reads[k.id]
				if !ok {
					preloaded[k] = prefetchedRef{err: resources.ErrNotFound}
					continue
				}
				preloaded[k] = prefetchedRef{resource: item.Resource, durable: item.Document, err: item.Err}
			}
		}
	}
	return preloaded
}

func (b *Bindings) bind(kind, pointer string, resource *resources.Resource, target GenerationTarget) *fault.Error {
	if kind == "context_cache" {
		tokens, ok := generationCacheInput(resource, target)
		if !ok {
			return fault.InvalidRequest("resource_affinity", "Recreate this cache with a qualified model, expiry and no cached tools.", &pointer)
		}
		b.CacheInput = tokens
	} else if target.BudgetError != nil {
		return target.BudgetError
	}
	serving := target.Provider.Connector().ServingIdentity(target.Provider.ID, target.Provider.RevisionID, target.Model)
	if b.Serving != nil && *b.Serving != serving {
		return fault.InvalidRequest("resource_affinity", "Generation references require the same native serving contract.", &pointer)
	}
	if b.Pin == nil {
		b.Pin = resource
	}
	b.Serving, b.Slot, b.Model = &serving, resource.SlotID, target.Model
	b.resolved[pointer] = resource.UpstreamID
	b.bound[kind+"\x00"+resource.UpstreamID] = resource
	b.Conversation = b.Conversation || kind == "conversation"
	b.OpaqueInput = b.OpaqueInput || PreviousResponse(resource) == nil
	return nil
}

func generationCacheInput(resource *resources.Resource, p GenerationTarget) (int64, bool) {
	var metadata struct {
		Model         string `json:"model"`
		Tokens        *int64 `json:"total_token_count"`
		NoCachedTools bool   `json:"no_cached_tools"`
	}
	if json.Unmarshal(resource.Metadata, &metadata) != nil || !p.Provider.Connector().CountsCachedContents() || resource.ExpiresAt == nil || !metadata.NoCachedTools || metadata.Model == "" || metadata.Tokens == nil || *metadata.Tokens < 0 || *metadata.Tokens > estimate.MaxTokens || strings.TrimPrefix(metadata.Model, "models/") != p.Provider.Connector().Model(p.Model) || !strings.HasPrefix(resource.UpstreamID, "cachedContents/") {
		return 0, false
	}
	return *metadata.Tokens, true
}

// A connection pin can also belong to a file, conversation or vector store.
// Only an actual prior response supplies the response parent relationship.
func PreviousResponse(pin *resources.Resource) *resources.Resource {
	if pin != nil && (pin.Kind == resources.KindResponse || pin.Kind == resources.KindStrictResponse) {
		return pin
	}
	return nil
}

func (b *Bindings) CheckDestination(provider *routing.Provider, model string, destination wire.Format, source oif.Document, allowProviderState bool) error {
	refs, err := InRequest(source, destination, allowProviderState)
	if err != nil {
		return &oif.Incompatibility{Code: "resource_affinity", Requirement: "native_resource_destination", Message: "The destination contains an invalid resource reference."}
	}
	resolved := b.Resolved()
	for _, ref := range refs {
		if resolved[ref.Pointer] != ref.ID {
			return &oif.Incompatibility{Code: "resource_affinity", Field: ref.Pointer, Requirement: "verified_resource_binding", Message: "Destination defaults cannot introduce unresolved provider resources."}
		}
	}
	if previous, present := source.Lookup("/previous_response_id"); present && previous.Kind() != oif.Null {
		id, valid := previous.Text()
		if !valid || id == "" || resolved["/previous_response_id"] != id {
			return &oif.Incompatibility{Code: "resource_affinity", Field: "/previous_response_id", Requirement: "verified_resource_binding", Message: "The destination has no verified prior response authority."}
		}
	}
	if b == nil {
		return nil
	}
	nativeFamily := b.Parsed.Family
	if nativeFamily == wire.GeminiStream {
		nativeFamily = wire.Gemini
	}
	if destination != nativeFamily || b.Serving == nil || *b.Serving != provider.Connector().ServingIdentity(provider.ID, provider.RevisionID, model) {
		return &oif.Incompatibility{Code: "resource_affinity", Requirement: "native_resource_destination", Message: "Provider resources require their verified native model and dialect."}
	}
	for pointer, id := range b.resolved {
		value, present := source.Lookup(pointer)
		actual, ok := value.Text()
		if !present || !ok || actual != id {
			return &oif.Incompatibility{Code: "resource_affinity", Field: pointer, Requirement: "preserved_resource_binding", Message: "The destination changed a verified resource reference."}
		}
	}
	return nil
}
