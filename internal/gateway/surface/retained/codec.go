package retained

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

// Decoding follows the endpoint contract, not just its HTTP verb. Multipart
// bodies remain byte-for-byte intact (including boundaries and file content).
func (s surface) readRetainedBody(r *http.Request, e retained.Endpoint) ([]byte, oif.Document, string, *fault.Error) {
	if e.Method != http.MethodPost && e.Method != http.MethodPatch {
		return nil, oif.Document{}, "", nil
	}
	if e.Action == "cancel" && (r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0) {
		return nil, oif.Document{}, "", nil
	}
	if isRetainedMultipart(r, e) {
		return s.readRetainedMultipart(r, e)
	}
	return s.readRetainedJSON(r)
}

func isRetainedMultipart(r *http.Request, e retained.Endpoint) bool {
	if e.Action != "create" {
		return false
	}
	return e.Operation == "skill" || e.Kind == "container_file" && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data")
}

func (s surface) readRetainedMultipart(r *http.Request, e retained.Endpoint) ([]byte, oif.Document, string, *fault.Error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, oif.Document{}, "", fault.ServerError(415, "unsupported_media_type", "Resource uploads require multipart/form-data.")
	}
	body, err := httpwire.Decode(r.Body, r.Header.Get("Content-Encoding"), s.kernel.Entry.Config.MaxBodyBytes)
	if err != nil {
		return nil, oif.Document{}, "", multipartDecodeError(err)
	}
	if measured, ok := r.Body.(*ingress.MeasuredBody); ok {
		measured.Decoded = int64(len(body))
	}
	source, failure := parseRetainedMultipartParts(body, params["boundary"], e)
	if failure != nil {
		return nil, oif.Document{}, "", failure
	}
	return body, source, r.Header.Get("Content-Type"), nil
}

func multipartDecodeError(err error) *fault.Error {
	if errors.Is(err, httpwire.ErrEncodingUnsupported) {
		return fault.ServerError(415, "unsupported_content_encoding", "Unsupported Content-Encoding on multipart upload.")
	}
	if errors.Is(err, httpwire.ErrBodyTooLarge) {
		return ingress.BodyTooLarge()
	}
	return ingress.BodyReadError(err)
}

func parseRetainedMultipartParts(body []byte, boundary string, e retained.Endpoint) (oif.Document, *fault.Error) {
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	parts := 0
	var fileID string
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return oif.Document{}, fault.InvalidRequest("invalid_request", "Invalid multipart upload.", nil)
		}
		parts++
		id, failure := readRetainedMultipartPart(part, e)
		if failure != nil {
			return oif.Document{}, failure
		}
		if id != "" {
			fileID = id
		}
	}
	if e.Kind != "container_file" {
		return oif.Document{}, nil
	}
	if parts != 1 {
		return oif.Document{}, fault.InvalidRequest("invalid_request", "Container uploads require exactly one file or file_id.", nil)
	}
	if fileID == "" {
		return oif.Document{}, nil
	}
	source, _ := oif.ParseJSON([]byte(`{"file_id":`+strconv.Quote(fileID)+`}`), oif.Limits{AllowDuplicateKeys: true})
	return source, nil
}

func readRetainedMultipartPart(part *multipart.Part, e retained.Endpoint) (string, *fault.Error) {
	name := part.FormName()
	if e.Kind == "container_file" && name == "file_id" {
		value, err := kernel.ReadBounded(part, 512)
		if err != nil || part.FileName() != "" || len(value) == 0 {
			return "", fault.InvalidRequest("invalid_resource_reference", "A multipart file_id must name one owned file.", nil)
		}
		return string(value), nil
	}
	if strings.HasSuffix(name, "_id") || strings.HasSuffix(name, "_ids") || e.Kind == "container_file" && name != "file" {
		return "", fault.InvalidRequest("invalid_resource_reference", "Multipart resource references are not supported.", nil)
	}
	if _, err := io.Copy(io.Discard, part); err != nil {
		return "", fault.InvalidRequest("invalid_request", "Invalid multipart upload.", nil)
	}
	return "", nil
}

func (s surface) readRetainedJSON(r *http.Request) ([]byte, oif.Document, string, *fault.Error) {
	body, failure := s.kernel.Entry.Gate.ReadBody(r)
	if failure != nil {
		return nil, oif.Document{}, "", failure
	}
	source, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: int(s.kernel.Entry.Config.MaxBodyBytes)})
	if err != nil || source.Root().Kind() != oif.Object {
		return nil, oif.Document{}, "", fault.InvalidRequest("invalid_request", "A valid JSON object is required.", nil)
	}
	return body, source, "application/json", nil
}

func encodeRetainedRequestBody(e retained.Endpoint, source oif.Document, contentType string) ([]byte, string, error) {
	if e.Kind != "container_file" || !strings.HasPrefix(contentType, "multipart/") {
		return source.Bytes(), contentType, nil
	}
	value, _ := source.Root().Lookup("file_id")
	id, ok := value.Text()
	if !ok || id == "" {
		return nil, "", resources.ErrContract
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("file_id", id); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), writer.FormDataContentType(), nil
}

func bindRetainedModel(source oif.Document, e retained.Endpoint, p *kernel.Pin) (oif.Document, error) {
	if e.Operation == "eval" {
		var changes []oif.Change
		err := walkRetainedEvalModels(source.Root(), "", func(pointer, model string) error {
			changes = append(changes, oif.Change{Pointer: pointer, Value: strconv.Quote(p.Provider.Connector().Model(model)), Origin: oif.ResourceBinding, Reason: "authorized evaluation serving model"})
			return nil
		})
		if err != nil {
			return oif.Document{}, err
		}
		return oif.Apply(source, changes)
	}
	field := "model"
	if e.Kind == "vertex_tuning_job" {
		field = "baseModel"
	} else if e.Operation != "compaction" && e.Operation != "context_cache" && e.Kind != "fine_tuning_job" {
		return source, nil
	}
	if e.Action != "create" && e.Operation != "compaction" {
		return source, nil
	}
	model := p.Provider.Connector().Model(p.Model)
	if e.Kind == "context_cache" {
		model = "models/" + strings.TrimPrefix(model, "models/")
	}
	return oif.Apply(source, []oif.Change{{Pointer: "/" + field, Value: strconv.Quote(model), Origin: oif.ResourceBinding, Reason: "selected route model"}})
}

// hasItemReference reports whether any input or conversation item references
// provider-held content by native ID. Such IDs name another caller's
// retained items under the shared provider credential, so the variant
// is refused until it can be resolved through owner-scoped bindings.
func hasItemReference(root oif.Value) bool {
	if root.Kind() != oif.Object {
		return false
	}
	for _, field := range []string{"input", "items"} {
		list, ok := root.Lookup(field)
		if !ok || list.Kind() != oif.Array {
			continue
		}
		if slices.ContainsFunc(list.Elements(), wire.IsResponsesItemReference) {
			return true
		}
	}
	return false
}

// retainedFileIDs collects the file handles a request body references,
// in first-seen order, so pin selection can bind to their owner.
func retainedFileIDs(v oif.Value) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(oif.Value)
	walk = func(value oif.Value) {
		switch value.Kind() {
		case oif.Array:
			for _, child := range value.Elements() {
				walk(child)
			}
		case oif.Object:
			for _, field := range value.Members() {
				if field.Name == "file_id" {
					if id, ok := field.Value.Text(); ok && id != "" && !seen[id] {
						seen[id] = true
						out = append(out, id)
					}
					continue
				}
				walk(field.Value)
			}
		}
	}
	walk(v)
	return out
}

type resolvedReference struct {
	resource         *resources.Resource
	responseContract *refs.StoredResponseContract
	durableContract  *refs.DurableDocument
}

type refCacheKey struct {
	kind string
	id   string
}

type resolvedReferenceEntry struct {
	ref resolvedReference
	err error
}

type requestRefCache struct {
	entries map[refCacheKey]resolvedReferenceEntry
}

func newRequestRefCache() *requestRefCache {
	return &requestRefCache{entries: map[refCacheKey]resolvedReferenceEntry{}}
}

func (s surface) getManyResources(ctx context.Context, keyID string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
	if s.refStoreGetMany != nil {
		return s.refStoreGetMany(ctx, keyID, lookups)
	}
	if s.store == nil {
		return nil, nil, resources.ErrNotFound
	}
	return s.store.GetMany(ctx, keyID, lookups)
}

func (s surface) readDurableBatch(ctx context.Context, kind, keyID string, ids []string) (map[string]refs.DurableRead, error) {
	if s.refReadDurableBatch != nil {
		return s.refReadDurableBatch(ctx, kind, keyID, ids)
	}
	if s.kernel.Refs == nil {
		return nil, resources.ErrNotFound
	}
	return s.kernel.Refs.ReadDurableBatch(ctx, kind, keyID, ids)
}

func (s surface) readResponseResource(ctx context.Context, keyID, id string) (*resources.Resource, *refs.StoredResponseContract, error) {
	if s.refReadResponse != nil {
		return s.refReadResponse(ctx, keyID, id)
	}
	if s.kernel.Refs == nil {
		return nil, nil, resources.ErrNotFound
	}
	return s.kernel.Refs.ReadResponseResource(ctx, keyID, id)
}

func (s surface) prefetchReferencedResources(ctx context.Context, keyID string, cache *requestRefCache, keys []refCacheKey) {
	if len(keys) == 0 {
		return
	}
	var standardKeys []refCacheKey
	var standardLookups []resources.LocalLookup
	var strictFileKeys []refCacheKey
	var strictFileIDs []string
	var strictResponseKeys []refCacheKey
	queued := make(map[refCacheKey]struct{}, len(keys))

	for _, key := range keys {
		if _, cached := cache.entries[key]; cached {
			continue
		}
		if _, seen := queued[key]; seen {
			continue
		}
		queued[key] = struct{}{}
		switch key.kind {
		case resources.KindResponse:
			if strings.HasPrefix(key.id, resources.KindStrictResponse+"_") {
				strictResponseKeys = append(strictResponseKeys, key)
				continue
			}
			standardKeys = append(standardKeys, key)
			standardLookups = append(standardLookups, resources.LocalLookup{Kind: resources.KindResponse, LocalID: key.id})
		case resources.KindFile:
			if refs.DurableKind(key.kind, key.id) == resources.KindStrictFile {
				strictFileKeys = append(strictFileKeys, key)
				strictFileIDs = append(strictFileIDs, key.id)
				continue
			}
			standardKeys = append(standardKeys, key)
			standardLookups = append(standardLookups, resources.LocalLookup{Kind: resources.KindFile, LocalID: key.id})
		case resources.KindGeminiFile:
			local, err := retainedGeminiFileID(key.id)
			if err != nil {
				cache.entries[key] = resolvedReferenceEntry{err: err}
				continue
			}
			standardKeys = append(standardKeys, key)
			standardLookups = append(standardLookups, resources.LocalLookup{Kind: key.kind, LocalID: local})
		default:
			standardKeys = append(standardKeys, key)
			standardLookups = append(standardLookups, resources.LocalLookup{Kind: key.kind, LocalID: key.id})
		}
	}

	if len(standardLookups) > 0 {
		found, errs, batchErr := s.getManyResources(ctx, keyID, standardLookups)
		if batchErr != nil {
			for _, key := range standardKeys {
				cache.entries[key] = resolvedReferenceEntry{err: batchErr}
			}
		} else {
			for i, key := range standardKeys {
				cache.entries[key] = resolvedReferenceEntry{ref: resolvedReference{resource: found[i]}, err: errs[i]}
			}
		}
	}

	if len(strictFileIDs) > 0 {
		reads, batchErr := s.readDurableBatch(ctx, resources.KindStrictFile, keyID, strictFileIDs)
		if batchErr != nil {
			for _, key := range strictFileKeys {
				cache.entries[key] = resolvedReferenceEntry{err: batchErr}
			}
		} else {
			for _, key := range strictFileKeys {
				item, ok := reads[key.id]
				if !ok {
					cache.entries[key] = resolvedReferenceEntry{err: resources.ErrNotFound}
					continue
				}
				cache.entries[key] = resolvedReferenceEntry{
					ref: resolvedReference{resource: item.Resource, durableContract: item.Document},
					err: item.Err,
				}
			}
		}
	}

	for _, key := range strictResponseKeys {
		bound, contract, err := s.readResponseResource(ctx, keyID, key.id)
		cache.entries[key] = resolvedReferenceEntry{
			ref: resolvedReference{resource: bound, responseContract: contract},
			err: err,
		}
	}
}

func (s surface) admitReferencedResource(ctx context.Context, x *kernel.Run, a authority.Authority, kind string, ref resolvedReference) *fault.Error {
	if s.refAdmit != nil {
		return s.refAdmit(ctx, x, a, kind, ref)
	}
	switch {
	case kind == resources.KindResponse:
		_, _, failure := s.kernel.Retained.AdmitStoredResponse(ctx, x, a, ref.resource, ref.responseContract, pinned.RetainedNewWork)
		return failure
	case kind == resources.KindFile && ref.durableContract != nil:
		// A file handle may name either the transformed or the
		// strict durable kind; resolve it through the durable
		// contract so strict handles keep their checks.
		_, _, failure := s.kernel.Retained.AdmitDurable(ctx, x, a, ref.resource, ref.durableContract, x.OperationName(), pinned.RetainedNewWork)
		return failure
	default:
		_, _, failure := s.kernel.Retained.ResolveResource(ctx, x, a, ref.resource, x.OperationName(), pinned.RetainedNewWork)
		return failure
	}
}

func collectPreparedRefKeys(prepared retained.PreparedRewrite) []refCacheKey {
	var keys []refCacheKey
	seen := map[refCacheKey]struct{}{}
	prepared.Visit(func(kind, id string) {
		key := refCacheKey{kind: kind, id: id}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	})
	return keys
}

// referencedResources resolves the retained resources a request body
// names through the endpoint's declared references, so pin selection
// can bind to their serving identity before dispatch.
func (s surface) referencedResources(ctx context.Context, x *kernel.Run, source oif.Document, e retained.Endpoint, cache *requestRefCache) ([]*resources.Resource, error) {
	if cache == nil {
		cache = newRequestRefCache()
	}
	prepared, err := retained.PrepareRewrite(source, requestRefsForSource(e, source))
	if err != nil {
		return nil, err
	}
	keys := collectPreparedRefKeys(prepared)
	s.prefetchReferencedResources(ctx, x.Caller.KeyID(), cache, keys)
	out := make([]*resources.Resource, 0, len(keys))
	for _, key := range keys {
		entry := cache.entries[key]
		if entry.err != nil {
			return nil, entry.err
		}
		if entry.ref.resource == nil {
			return nil, resources.ErrNotFound
		}
		out = append(out, entry.ref.resource)
	}
	return out, nil
}

func (s surface) rewriteRetainedRequest(ctx context.Context, x *kernel.Run, a authority.Authority, p *kernel.Pin, route *routing.Route, source oif.Document, e retained.Endpoint, cache *requestRefCache) (oif.Document, error) {
	if (e.Operation == "conversation" || e.Operation == "compaction") && hasItemReference(source.Root()) {
		return oif.Document{}, errors.New("item_reference inputs are not supported")
	}
	if cache == nil {
		cache = newRequestRefCache()
	}
	prepared, err := retained.PrepareRewrite(source, requestRefsForSource(e, source))
	if err != nil {
		return oif.Document{}, err
	}
	keys := collectPreparedRefKeys(prepared)
	s.prefetchReferencedResources(ctx, x.Caller.KeyID(), cache, keys)
	rewritten, err := prepared.Bind(func(kind, id string) (string, error) {
		return s.rewriteRetainedReference(ctx, x, a, p, route, kind, id, cache)
	})
	if err != nil {
		return oif.Document{}, err
	}
	return bindRetainedModel(rewritten, e, p)
}

func (s surface) rewriteRetainedReference(ctx context.Context, x *kernel.Run, a authority.Authority, p *kernel.Pin, route *routing.Route, kind, id string, cache *requestRefCache) (string, error) {
	if s.store == nil && s.refStoreGetMany == nil {
		return "", resources.ErrNotFound
	}
	entry, ok := cache.entries[refCacheKey{kind: kind, id: id}]
	if !ok || entry.err != nil || entry.ref.resource == nil {
		return "", resources.ErrNotFound
	}
	ref := entry.ref
	if failure := s.admitReferencedResource(ctx, x, a, kind, ref); failure != nil {
		return "", resources.ErrNotFound
	}
	if !pinned.RetainedAffinity(ref.resource, &p.Binding, route) || refs.RetainedUnsettled(ref.resource.State) {
		return "", resources.ErrNotFound
	}
	if kind == resources.KindGeminiFile {
		return retainedGeminiFileURI(ref.resource, p)
	}
	return ref.resource.UpstreamID, nil
}

func (s surface) retainedQuery(ctx context.Context, x *kernel.Run, e retained.Endpoint, resource *resources.Resource, raw url.Values) (url.Values, *fault.Error) {
	out := url.Values{}
	for name, values := range raw {
		for _, v := range values {
			mapped, include, err := s.retainedQueryParam(ctx, x, e, resource, name, v)
			if err != nil {
				return nil, err
			}
			if include {
				out.Add(name, mapped)
			}
		}
	}
	return out, nil
}

func (s surface) retainedQueryParam(ctx context.Context, x *kernel.Run, e retained.Endpoint, resource *resources.Resource, name, v string) (string, bool, *fault.Error) {
	switch name {
	case "key":
		if e.Surface != "gemini" || v == "" {
			return "", false, fault.InvalidRequest("invalid_parameter", "Unsupported query parameter.", &name)
		}
		return "", false, nil
	case "limit", "page_size", "pageSize":
		n, err := strconv.Atoi(v)
		if e.Action != "list" || err != nil || n < 1 || n > 1000 {
			return "", false, fault.InvalidRequest("invalid_parameter", "Page size must be between 1 and 1000.", &name)
		}
		return v, true, nil
	case "order":
		if e.Action != "list" || (v != "asc" && v != "desc") {
			return "", false, fault.InvalidRequest("invalid_parameter", "order must be asc or desc.", &name)
		}
		return v, true, nil
	case "filter":
		if e.Action != "list" || e.Kind != "vector_store_file" || !validVectorStoreFilter(v) {
			return "", false, fault.InvalidRequest("invalid_parameter", "Unsupported list filter.", &name)
		}
		return v, true, nil
	case "after", "before", "after_id", "before_id":
		mapped, err := s.resolveQueryCursor(ctx, x, e, resource, name, v)
		return mapped, err == nil, err
	case "beta":
		// The pinned Anthropic SDK appends ?beta=true to every
		// Skills and Skill Versions request; forward it unchanged.
		if e.Operation != "skill" || v != "true" {
			return "", false, fault.InvalidRequest("invalid_parameter", "Unsupported query parameter.", &name)
		}
		return v, true, nil
	case "page":
		// Skills lists paginate with the provider's opaque page
		// token (the previous response's next_page), not a gateway
		// resource ID, so it passes through without a binding lookup.
		if e.Operation != "skill" || e.Action != "list" || v == "" {
			return "", false, fault.InvalidRequest("invalid_parameter", "Unsupported query parameter.", &name)
		}
		return v, true, nil
	case "updateMask":
		if e.Kind != "context_cache" || e.Action != "patch" {
			return "", false, fault.InvalidRequest("invalid_parameter", "Unsupported query parameter.", &name)
		}
		if !validCacheUpdateMask(v) {
			return "", false, fault.InvalidRequest("invalid_parameter", "Only cache expiration can be updated.", &name)
		}
		return v, true, nil
	default:
		return v, true, nil
	}
}

func (s surface) resolveQueryCursor(ctx context.Context, x *kernel.Run, e retained.Endpoint, resource *resources.Resource, name, v string) (string, *fault.Error) {
	if e.Action != "list" {
		return "", fault.InvalidRequest("invalid_parameter", "Cursor is only valid on a collection.", &name)
	}
	bound, err := s.store.Get(ctx, e.Kind, x.Caller.KeyID(), v)
	if err != nil || resource == nil || bound.ParentID == nil || *bound.ParentID != resource.UUID || bound.RouteRevisionID != resource.RouteRevisionID || !refs.SamePin(bound, resource) {
		return "", fault.InvalidRequest("invalid_resource_reference", "The cursor is unavailable under this parent.", &name)
	}
	return bound.UpstreamID, nil
}

func validVectorStoreFilter(v string) bool {
	return v == "in_progress" || v == "completed" || v == "failed" || v == "cancelled"
}

func validCacheUpdateMask(v string) bool {
	for field := range strings.SplitSeq(v, ",") {
		if field != "ttl" && field != "expire_time" && field != "expireTime" {
			return false
		}
	}
	return true
}
