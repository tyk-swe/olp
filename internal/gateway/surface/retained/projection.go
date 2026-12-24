package retained

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/resources"
)

var errBindingUnavailable = errors.New("retained resource binding unavailable")

func bindingStoreError(err error) error {
	if errors.Is(err, resources.ErrNotFound) || errors.Is(err, resources.ErrContract) {
		return err
	}
	return fmt.Errorf("%w: %w", errBindingUnavailable, err)
}

func projectionError(exchange *kernel.PinnedExchange, err error) *fault.Error {
	if errors.Is(err, errBindingUnavailable) {
		exchange.Interrupt(kernel.ClassProtocol, true)
		return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Resource identity bindings are unavailable.")
	}
	exchange.InvalidNative()
	return fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The provider response contained an unbound resource identity.")
}

func BodyDigest(p *resourcehttp.Service) func(retained.Endpoint, string, []byte, string) ([]byte, *fault.Error) {
	return func(e retained.Endpoint, slug string, body []byte, contentType string) ([]byte, *fault.Error) {
		return bodyDigest(p, e, slug, body, contentType)
	}
}

func bodyDigest(p *resourcehttp.Service, e retained.Endpoint, slug string, body []byte, contentType string) ([]byte, *fault.Error) {
	if !strings.HasPrefix(contentType, "multipart/") {
		return p.RetainedSubmissionDigest(e, slug, body)
	}
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "Invalid multipart upload.", nil)
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	type partContent struct {
		Header map[string][]string
		Body   []byte
		field  string
	}
	var parts []partContent
	for {
		part, readErr := reader.NextRawPart()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, fault.InvalidRequest("invalid_request", "Invalid multipart upload.", nil)
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return nil, ingress.BodyReadError(err)
		}
		parts = append(parts, partContent{Header: part.Header, Body: data, field: multipartMetadataField(part)})
	}
	compare := func(a, b partContent) int {
		if a.field == "" || b.field == "" {
			return strings.Compare(b.field, a.field)
		}
		return strings.Compare(a.field, b.field)
	}
	sorted := slices.SortedStableFunc(slices.Values(parts), compare)
	encoded, _ := json.Marshal(sorted)
	return p.RetainedPayloadDigest(e, slug, encoded)
}

func multipartMetadataField(part *multipart.Part) string {
	disposition, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	name := params["name"]
	if _, hasFilename := params["filename"]; err != nil || disposition != "form-data" || hasFilename || name == "file" || name == "files[]" {
		return ""
	}
	return name
}

func requestRefs(e retained.Endpoint) map[string]string {
	refs := map[string]string{}
	switch e.Operation {
	case "fine_tuning":
		refs["training_file"] = resources.KindFile
		refs["validation_file"] = resources.KindFile
	case "vector_store", "container":
		refs["file_ids"] = resources.KindFile
		refs["file_id"] = resources.KindFile
	case "eval":
		refs["file_id"] = resources.KindFile
	case "conversation", "compaction":
		refs["vector_store_id"] = "vector_store"
		refs["file_id"] = resources.KindFile
		refs["previous_response_id"] = resources.KindResponse
		refs["call_id"] = retained.Literal
		refs["item_id"] = retained.Literal
		refs["id"] = retained.Literal
	case "retrieval":
		refs["file_id"] = resources.KindFile
	case "context_cache":
		refs["file_uri"] = resources.KindGeminiFile
		refs["fileUri"] = resources.KindGeminiFile
	}
	return refs
}

func requestRefsForSource(e retained.Endpoint, source oif.Document) map[string]string {
	refs := requestRefs(e)
	if e.Operation == "eval" {
		add := func(root oif.Value, path string) {
			data, _ := root.Lookup("data_source")
			value, _ := data.Lookup("source")
			kind, _ := value.Lookup("type")
			switch text, _ := kind.Text(); text {
			case "file_id":
				refs[path+"/data_source/source/id"] = resources.KindFile
			case "file_content":
				refs[path+"/data_source/source/content"] = retained.Opaque
			}
		}
		add(source.Root(), "")
		if e.Action == "list" {
			items, _ := source.Root().Lookup(e.Collection)
			for i, item := range items.Elements() {
				add(item, "/"+e.Collection+"/"+strconv.Itoa(i))
			}
		}
	}
	return refs
}

func responseRefs(e retained.Endpoint, source oif.Document) map[string]string {
	refs := requestRefsForSource(e, source)
	switch e.Operation {
	case "fine_tuning":
		refs["organization_id"] = retained.Literal
		refs["fine_tuning_job_id"] = "fine_tuning_job"
		refs["result_files"] = resources.KindFile
		refs["run_id"] = retained.Literal
	case "vector_store":
		refs["vector_store_id"] = "vector_store"
	case "container":
		refs["container_id"] = "container"
	case "eval":
		refs["eval_id"] = "eval"
		refs["run_id"] = "eval_run"
		refs["datasource_item_id"] = retained.Literal
		addCriteria := func(root oif.Value, path string) {
			criteria, _ := root.Lookup("testing_criteria")
			for i := range criteria.Elements() {
				refs[path+"/testing_criteria/"+strconv.Itoa(i)+"/id"] = retained.Literal
			}
		}
		addCriteria(source.Root(), "")
		if e.Action == "list" {
			items, _ := source.Root().Lookup(e.Collection)
			for i, item := range items.Elements() {
				addCriteria(item, "/"+e.Collection+"/"+strconv.Itoa(i))
			}
		}
	case "conversation":
		refs["conversation_id"] = "conversation"
		refs["id"] = retained.Literal
	case "skill":
		refs["skill_id"] = "skill"
		refs["latest_version_id"] = "skill_version"
	case "compaction":
		refs["id"] = retained.Literal
		refs["/id"] = retained.Literal
	}
	if e.Operation != "compaction" && e.Operation != "retrieval" {
		if e.Action == "list" || e.Kind == "conversation_item" && e.Action == "create" {
			items, _ := source.Root().Lookup(e.Collection)
			for i := range items.Elements() {
				refs["/"+e.Collection+"/"+strconv.Itoa(i)+"/"+e.Identity] = e.Kind
			}
			refs["first_id"], refs["last_id"] = e.Kind, e.Kind
		} else if e.Kind == "conversation_item" && e.Action == "delete" {
			refs["/"+e.Identity] = "conversation"
		} else {
			refs["/"+e.Identity] = e.Kind
		}
	}
	return refs
}

func createIDs(e retained.Endpoint, body []byte) ([]string, error) {
	source, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: pinned.RetainedBodyLimit})
	if err != nil || source.Root().Kind() != oif.Object {
		return nil, resources.ErrContract
	}
	objects := []oif.Value{source.Root()}
	if e.Kind == "conversation_item" && e.Action == "create" {
		items, ok := source.Root().Lookup(e.Collection)
		if !ok || items.Kind() != oif.Array {
			return nil, resources.ErrContract
		}
		objects = items.Elements()
	}
	ids := make([]string, 0, len(objects))
	seen := map[string]bool{}
	for _, object := range objects {
		value, _ := object.Lookup(e.Identity)
		id, ok := value.Text()
		if !ok || id == "" || len(id) > 512 || seen[id] {
			return nil, resources.ErrContract
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

func discoveredChild(parent *resources.Resource, kind, id string, item oif.Value, e retained.Endpoint, now time.Time) (*resources.Resource, error) {
	child := *parent
	child.UUID, child.ID = [16]byte{}, ""
	child.Kind, child.UpstreamID, child.State = kind, id, "active"
	child.ParentID, child.SubmissionID = &parent.UUID, nil
	child.ExpiresAt, child.RetainedAccounting = nil, nil
	child.CreatedAt, child.UpdatedAt = time.Time{}, time.Time{}
	var inherited map[string]json.RawMessage
	if json.Unmarshal(parent.Metadata, &inherited) != nil {
		return nil, resources.ErrContract
	}
	metadata := map[string]json.RawMessage{}
	for _, field := range []string{"upstream_model", "contract_revision", "authorized_models", "serving_models", "memory_tier"} {
		if value, present := inherited[field]; present {
			metadata[field] = value
		}
	}
	child.Metadata, _ = json.Marshal(metadata)
	if item.Kind() == oif.Object {
		document, err := oif.ParseJSON([]byte(item.Raw()), oif.Limits{AllowDuplicateKeys: true, MaxBytes: pinned.RetainedBodyLimit})
		if err != nil {
			return nil, err
		}
		if err := resources.EnrichRetained(&child, e, document, now); err != nil {
			return nil, err
		}
	}
	return &child, nil
}

type genericProjection struct {
	surface     surface
	resource    *resources.Resource
	endpoint    retained.Endpoint
	nativeItems map[string]oif.Value
	resultFiles map[string]bool
	preloaded   map[genericRefKey]preloadedRef
}

type genericRefKey struct {
	ownerID  uuid.UUID
	identity nativeIdentityKey
}

type preloadedRef struct {
	resource *resources.Resource
	err      error
}

type genericProjectionInput struct {
	resource *resources.Resource
	source   oif.Document
	rewrite  retained.PreparedRewrite
}

func (s surface) projectGeneric(ctx context.Context, resource *resources.Resource, e retained.Endpoint, source oif.Document, rewrite retained.PreparedRewrite) ([]byte, error) {
	p := genericProjection{
		surface:     s,
		resource:    resource,
		endpoint:    e,
		nativeItems: indexNativeItems(e, source),
		resultFiles: indexResultFiles(e, source),
	}
	projected, err := rewrite.Bind(func(kind, id string) (string, error) {
		return p.bindReference(ctx, kind, id)
	})
	if err != nil {
		return nil, err
	}
	return projected.Bytes(), nil
}

// projectGenerics pre-fetches all non-self reference lookups across a wave of
// generic retained items in a single batched PostgreSQL round trip before
// binding each item in deterministic order.
func (s surface) projectGenerics(ctx context.Context, e retained.Endpoint, items []genericProjectionInput) ([][]byte, int, error) {
	if len(items) == 0 {
		return nil, -1, nil
	}
	var queries []resources.ReferenceQuery
	var queryKeys []genericRefKey
	seen := make(map[genericRefKey]struct{})
	if e.Operation != "retrieval" && s.store != nil {
		for _, item := range items {
			if item.resource == nil {
				continue
			}
			p := genericProjection{surface: s, resource: item.resource, endpoint: e}
			item.rewrite.Visit(func(kind, id string) {
				if kind == item.resource.Kind && id == item.resource.UpstreamID {
					return
				}
				identity, isAncestor := p.resolveParentIdentity(kind, id)
				if isAncestor {
					return
				}
				key := genericRefKey{ownerID: item.resource.UUID, identity: makeNativeIdentityKey(identity)}
				if _, ok := seen[key]; !ok {
					seen[key] = struct{}{}
					queryKeys = append(queryKeys, key)
					queries = append(queries, resources.ReferenceQuery{Owner: item.resource, Identity: identity})
				}
			})
		}
	}
	var preloaded map[genericRefKey]preloadedRef
	if len(queries) > 0 {
		found, errs, batchErr := s.store.GetReferencesOf(ctx, queries)
		if batchErr != nil {
			return nil, 0, bindingStoreError(batchErr)
		}
		preloaded = make(map[genericRefKey]preloadedRef, len(queries))
		for i, key := range queryKeys {
			preloaded[key] = preloadedRef{resource: found[i], err: errs[i]}
		}
	}
	out := make([][]byte, len(items))
	for i, item := range items {
		p := genericProjection{
			surface:     s,
			resource:    item.resource,
			endpoint:    e,
			nativeItems: indexNativeItems(e, item.source),
			resultFiles: indexResultFiles(e, item.source),
			preloaded:   preloaded,
		}
		projected, err := item.rewrite.Bind(func(kind, id string) (string, error) {
			return p.bindReference(ctx, kind, id)
		})
		if err != nil {
			return nil, i, err
		}
		out[i] = projected.Bytes()
	}
	return out, -1, nil
}

func indexNativeItems(e retained.Endpoint, source oif.Document) map[string]oif.Value {
	if e.Action != "list" {
		return nil
	}
	nativeItems := map[string]oif.Value{}
	items, _ := source.Root().Lookup(e.Collection)
	for _, item := range items.Elements() {
		identity, _ := item.Lookup(e.Identity)
		if id, valid := identity.Text(); valid {
			nativeItems[id] = item
		}
	}
	return nativeItems
}

func indexResultFiles(e retained.Endpoint, source oif.Document) map[string]bool {
	if e.Operation != "fine_tuning" {
		return nil
	}
	files, present := source.Root().Lookup("result_files")
	if !present || files.Kind() != oif.Array {
		return nil
	}
	resultFiles := map[string]bool{}
	for _, file := range files.Elements() {
		if id, ok := file.Text(); ok {
			resultFiles[id] = true
		}
	}
	return resultFiles
}

func (p genericProjection) bindReference(ctx context.Context, kind, id string) (string, error) {
	if p.resource == nil {
		return "", resources.ErrNotFound
	}
	if kind == p.resource.Kind && id == p.resource.UpstreamID {
		return p.resource.ID, nil
	}
	identity, isAncestor := p.resolveParentIdentity(kind, id)
	if isAncestor {
		return p.resolveAncestor(ctx, kind, id)
	}
	bound, err := p.lookupOrDiscover(ctx, identity, kind, id)
	if err != nil {
		return "", err
	}
	if err := p.discoverCheckpointModels(ctx, bound, kind, id); err != nil {
		return "", err
	}
	return bound.ID, nil
}

func (p genericProjection) resolveParentIdentity(kind, id string) (resources.NativeIdentity, bool) {
	identity := p.resource.NativeIdentity()
	identity.Kind, identity.UpstreamID, identity.ParentID = kind, id, nil
	switch {
	case kind == p.endpoint.Kind:
		if p.endpoint.Action == "list" {
			identity.ParentID = &p.resource.UUID
		} else {
			identity.ParentID = p.resource.ParentID
		}
		return identity, false
	case kind == "skill_version" && p.resource.Kind == "skill":
		identity.ParentID = &p.resource.UUID
		return identity, false
	case p.resource.ParentID != nil && len(p.endpoint.Ancestors) > 0 && kind == p.endpoint.Ancestors[len(p.endpoint.Ancestors)-1]:
		return resources.NativeIdentity{}, true
	default:
		return identity, false
	}
}

func (p genericProjection) resolveAncestor(ctx context.Context, kind, id string) (string, error) {
	parent, err := p.surface.store.GetByUUID(ctx, *p.resource.ParentID, p.resource.APIKeyID)
	if err != nil {
		return "", bindingStoreError(err)
	}
	if parent.Kind != kind || parent.UpstreamID != id {
		return "", resources.ErrNotFound
	}
	return parent.ID, nil
}

func (p genericProjection) lookupReference(ctx context.Context, identity resources.NativeIdentity) (*resources.Resource, error) {
	var bound *resources.Resource
	var err error
	if p.preloaded != nil && p.resource != nil {
		key := genericRefKey{ownerID: p.resource.UUID, identity: makeNativeIdentityKey(identity)}
		if cached, ok := p.preloaded[key]; ok {
			bound, err = cached.resource, cached.err
		} else {
			bound, err = p.surface.resultReference(ctx, p.endpoint, p.resource, identity)
		}
	} else {
		bound, err = p.surface.resultReference(ctx, p.endpoint, p.resource, identity)
	}
	if errors.Is(err, resources.ErrNotFound) && identity.Kind == resources.KindFile {
		strictIdentity := identity
		strictIdentity.Kind = resources.KindStrictFile
		return p.surface.resultReference(ctx, p.endpoint, p.resource, strictIdentity)
	}
	return bound, err
}

func (p genericProjection) lookupOrDiscover(ctx context.Context, identity resources.NativeIdentity, kind, id string) (*resources.Resource, error) {
	bound, err := p.lookupReference(ctx, identity)
	if err == nil {
		return bound, nil
	}
	if !errors.Is(err, resources.ErrNotFound) || !p.canDiscoverChild(kind, id) {
		return nil, bindingStoreError(err)
	}
	return p.discoverChild(ctx, kind, id)
}

func (p genericProjection) canDiscoverChild(kind, id string) bool {
	if kind == p.endpoint.Kind && p.endpoint.Action == "list" && len(p.endpoint.Ancestors) > 0 {
		return true
	}
	if kind == "skill_version" && p.resource.Kind == "skill" {
		return true
	}
	return p.isResultFile(kind, id)
}

func (p genericProjection) isResultFile(kind, id string) bool {
	return kind == resources.KindFile && p.resultFiles[id]
}

func (p genericProjection) discoverChild(ctx context.Context, kind, id string) (*resources.Resource, error) {
	item := p.nativeItems[id]
	child, err := discoveredChild(p.resource, kind, id, item, p.endpoint, p.surface.kernel.Entry.Now())
	if err != nil {
		return nil, err
	}
	if p.isResultFile(kind, id) {
		child.ContractVersion = nil
		child.Metadata, _ = json.Marshal(map[string]string{
			"upstream_model": refs.ResourceModel(p.resource),
			"file_operation": "fine_tuning",
			"purpose":        "fine-tune-results",
		})
	}
	submission, err := evalRunSubmissionMarker(kind, item)
	if err != nil {
		return nil, err
	}
	bound, err := p.surface.lifecycle.BindDiscovered(ctx, child, submission...)
	if err != nil {
		return nil, bindingStoreError(err)
	}
	return bound, nil
}

func evalRunSubmissionMarker(kind string, item oif.Value) ([]uuid.UUID, error) {
	if kind != "eval_run" {
		return nil, nil
	}
	metadata, _ := item.Lookup("metadata")
	marker, present := metadata.Lookup(resources.RetainedSubmissionMarkerField)
	if !present || marker.Kind() == oif.Null {
		return nil, nil
	}
	text, valid := marker.Text()
	original, err := uuid.Parse(text)
	if !valid || err != nil || original == uuid.Nil || original.String() != text {
		return nil, resources.ErrContract
	}
	return []uuid.UUID{original}, nil
}

func (p genericProjection) discoverCheckpointModels(ctx context.Context, bound *resources.Resource, kind, id string) error {
	item := p.nativeItems[id]
	if kind != "fine_tuning_checkpoint" || item.Kind() != oif.Object {
		return nil
	}
	checkpoint, err := oif.ParseJSON([]byte(item.Raw()), oif.Limits{AllowDuplicateKeys: true, MaxBytes: pinned.RetainedBodyLimit})
	if err != nil {
		return err
	}
	if err := p.surface.retained.DiscoverRetainedModels(ctx, bound, checkpoint); err != nil {
		return bindingStoreError(err)
	}
	return nil
}

func (s surface) resultReference(ctx context.Context, e retained.Endpoint, owner *resources.Resource, identity resources.NativeIdentity) (*resources.Resource, error) {
	if e.Operation == "retrieval" {
		return s.store.GetByUpstream(ctx, identity)
	}
	return s.store.GetReferenceOf(ctx, owner, identity)
}
