package refs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/resources"
)

type Resolve func(kind, upstream string) (string, error)

func QuotedResponseID(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

// Stored input-item collections use the same documented input positions as a
// Responses request. Resolve each native reference under the stored response's
// owner and pin before returning a collection that callers can replay.
func InInputItems(source oif.Document) ([]Reference, error) {
	items, present := source.Root().Lookup("data")
	if source.Root().Kind() != oif.Object || !present || items.Kind() != oif.Array {
		return nil, resources.ErrContract
	}
	payload := []byte(`{"input":` + items.Raw() + `}`)
	request, err := oif.ParseJSON(payload, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(payload)})
	if err != nil {
		return nil, err
	}
	return InRequest(request, wire.Responses, true)
}

func ProjectInputItems(source oif.Document, refs []Reference, resolve Resolve) (oif.Document, error) {
	var changes []oif.Change
	for _, ref := range refs {
		local, err := resolve(ref.Kind, ref.ID)
		if err != nil || local == "" {
			return oif.Document{}, resources.ErrNotFound
		}
		changes = append(changes, oif.Change{Pointer: "/data" + strings.TrimPrefix(ref.Pointer, "/input"), Value: QuotedResponseID(local), Origin: oif.ResourceBinding, Reason: "owned stored input reference"})
	}
	return oif.Apply(source, changes)
}

var (
	sseDataMarker              = []byte("\ndata: ")
	candidateConversation      = []byte("conversation")
	candidateFileSearch        = []byte("file_search")
	candidateCodeInterpreter   = []byte("code_interpreter_call")
	candidateFileCitation      = []byte("file_citation")
	candidateContainerCitation = []byte("container_file_citation")
	candidateUnicodeEscape     = []byte(`\u`)
)

func hasResultReferenceCandidate(payload []byte) bool {
	return bytes.Contains(payload, candidateConversation) ||
		bytes.Contains(payload, candidateFileSearch) ||
		bytes.Contains(payload, candidateCodeInterpreter) ||
		bytes.Contains(payload, candidateFileCitation) ||
		bytes.Contains(payload, candidateContainerCitation) ||
		bytes.Contains(payload, candidateUnicodeEscape)
}

func sseJSONPayload(frame []byte) (prefix, payload []byte, ok bool) {
	i := bytes.Index(frame, sseDataMarker)
	if i < 0 {
		return nil, nil, false
	}
	end := i + len(sseDataMarker)
	payload = bytes.TrimSpace(frame[end:])
	if len(payload) == 0 || payload[0] != '{' || !hasResultReferenceCandidate(payload) {
		return nil, nil, false
	}
	return frame[:end], payload, true
}

func ProjectDocument(doc oif.Document, limits oif.Limits, resolve Resolve, allowProviderState bool) (oif.Document, bool, error) {
	if !doc.Valid() {
		return oif.Document{}, false, &oif.SourceError{Code: "missing_document"}
	}
	maxBytes := limits.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	if doc.Len() > maxBytes {
		return oif.Document{}, false, &oif.SourceError{Code: "byte_limit"}
	}
	changes, err := (projection{resolve, allowProviderState}).result(doc.Root())
	if err != nil {
		return oif.Document{}, false, err
	}
	if len(changes) == 0 {
		return doc, false, nil
	}
	projected, err := oif.Apply(doc, changes)
	if err != nil {
		return oif.Document{}, false, err
	}
	return projected, true, nil
}

func projectJSON(body []byte, limits oif.Limits, resolve Resolve, allowProviderState bool) ([]byte, bool, error) {
	doc, err := ingress.ParseJSON(body, limits)
	if err != nil {
		return nil, false, err
	}
	projected, changed, err := ProjectDocument(doc, limits, resolve, allowProviderState)
	if err != nil {
		return nil, false, err
	}
	if !changed {
		return body, false, nil
	}
	return projected.Bytes(), true, nil
}

func FrameHasReferenceCandidate(frame []byte) bool {
	_, _, ok := sseJSONPayload(frame)
	return ok
}

type projection struct {
	Resolve
	allowProviderState bool
}

func ProjectBody(body []byte, limits oif.Limits, resolve Resolve, allowProviderState bool) ([]byte, error) {
	maxBytes := limits.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	if len(body) > maxBytes {
		return nil, &oif.SourceError{Code: "byte_limit"}
	}
	if !hasResultReferenceCandidate(body) {
		return body, nil
	}
	out, _, err := projectJSON(body, limits, resolve, allowProviderState)
	return out, err
}

func ProjectFrame(frame []byte, limits oif.Limits, resolve Resolve, allowProviderState bool) ([]byte, error) {
	prefix, payload, ok := sseJSONPayload(frame)
	if !ok {
		return frame, nil
	}
	projected, changed, err := projectJSON(payload, limits, resolve, allowProviderState)
	if err != nil {
		return nil, err
	}
	if !changed {
		return frame, nil
	}
	return slices.Concat(prefix, projected, []byte("\n\n")), nil
}

func (resolve projection) result(root oif.Value) ([]oif.Change, error) {
	response, pointer := wholeResponse(root)
	whole, err := resolve.response(response, pointer)
	if err != nil {
		return nil, err
	}
	item, _ := root.Lookup("item")
	items, err := resolve.item(item, "/item")
	if err != nil {
		return nil, err
	}
	part, _ := root.Lookup("part")
	parts, err := resolve.content(part, "/part")
	if err != nil {
		return nil, err
	}
	annotation, _ := root.Lookup("annotation")
	annotations, err := resolve.annotation(annotation, "/annotation")
	if err != nil {
		return nil, err
	}
	return slices.Concat(whole, items, parts, annotations), nil
}

func wholeResponse(root oif.Value) (oif.Value, string) {
	if nested, present := root.Lookup("response"); present {
		return nested, "/response"
	}
	return root, ""
}

func (resolve projection) response(value oif.Value, pointer string) ([]oif.Change, error) {
	conversation, err := resolve.conversation(value, pointer+"/conversation")
	if err != nil {
		return nil, err
	}
	tools, _ := value.Lookup("tools")
	stores, err := resolve.each(tools, pointer+"/tools", resolve.searchedStores)
	if err != nil {
		return nil, err
	}
	output, _ := value.Lookup("output")
	items, err := resolve.each(output, pointer+"/output", resolve.item)
	if err != nil {
		return nil, err
	}
	return slices.Concat(conversation, stores, items), nil
}

func (resolve projection) conversation(response oif.Value, pointer string) ([]oif.Change, error) {
	conversation, present := response.Lookup("conversation")
	if !present || conversation.Kind() == oif.Null {
		return nil, nil
	}
	if conversation.Kind() != oif.Object {
		return resolve.bind(conversation, pointer, "conversation")
	}
	id, _ := conversation.Lookup("id")
	return resolve.bind(id, pointer+"/id", "conversation")
}

func (resolve projection) searchedStores(tool oif.Value, pointer string) ([]oif.Change, error) {
	kind, _ := tool.Lookup("type")
	if name, _ := kind.Text(); name != "file_search" {
		return nil, nil
	}
	ids, _ := tool.Lookup("vector_store_ids")
	return resolve.each(ids, pointer+"/vector_store_ids", func(id oif.Value, pointer string) ([]oif.Change, error) {
		return resolve.bind(id, pointer, "vector_store")
	})
}

func (resolve projection) item(value oif.Value, pointer string) ([]oif.Change, error) {
	kind, _ := value.Lookup("type")
	name, _ := kind.Text()
	if !resolve.allowProviderState && name == "code_interpreter_call" {
		return nil, resources.ErrContract
	}
	found, err := resolve.searched(name, value, pointer)
	if err != nil {
		return nil, err
	}
	parts, _ := value.Lookup("content")
	cited, err := resolve.each(parts, pointer+"/content", resolve.content)
	if err != nil {
		return nil, err
	}
	return slices.Concat(found, cited), nil
}

func (resolve projection) searched(name string, item oif.Value, pointer string) ([]oif.Change, error) {
	if name != "file_search_call" {
		return nil, nil
	}
	results, _ := item.Lookup("results")
	return resolve.each(results, pointer+"/results", resolve.searchResult)
}

func (resolve projection) searchResult(result oif.Value, pointer string) ([]oif.Change, error) {
	file, _ := result.Lookup("file_id")
	files, err := resolve.bind(file, pointer+"/file_id", resources.KindFile)
	if err != nil {
		return nil, err
	}
	store, _ := result.Lookup("vector_store_id")
	stores, err := resolve.bind(store, pointer+"/vector_store_id", "vector_store")
	if err != nil {
		return nil, err
	}
	return slices.Concat(files, stores), nil
}

func (resolve projection) content(value oif.Value, pointer string) ([]oif.Change, error) {
	annotations, _ := value.Lookup("annotations")
	return resolve.each(annotations, pointer+"/annotations", resolve.annotation)
}

func (resolve projection) annotation(value oif.Value, pointer string) ([]oif.Change, error) {
	kind, _ := value.Lookup("type")
	switch name, _ := kind.Text(); name {
	case "container_file_citation":
		if resolve.allowProviderState {
			return nil, nil
		}
		return nil, resources.ErrContract
	case "file_citation":
		id, _ := value.Lookup("file_id")
		return resolve.bind(id, pointer+"/file_id", resources.KindFile)
	}
	return nil, nil
}

func (resolve projection) each(list oif.Value, pointer string, one func(oif.Value, string) ([]oif.Change, error)) ([]oif.Change, error) {
	var out []oif.Change
	for i, value := range list.Elements() {
		changes, err := one(value, pointer+"/"+strconv.Itoa(i))
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	}
	return out, nil
}

func (resolve projection) bind(value oif.Value, pointer, kind string) ([]oif.Change, error) {
	if value.Kind() == oif.Absent || value.Kind() == oif.Null {
		return nil, nil
	}
	id, valid := value.Text()
	if !valid || id == "" {
		return nil, resources.ErrContract
	}
	local, err := resolve.Resolve(kind, id)
	if err != nil || local == "" {
		return nil, resources.ErrNotFound
	}
	return []oif.Change{{Pointer: pointer, Value: QuotedResponseID(local), Origin: oif.ResourceBinding, Reason: "owned generation result reference"}}, nil
}

func NativeResultLookup(ctx context.Context, store *resources.Store, identity resources.NativeIdentity, storedAt *time.Time) func(kind, upstream string) (*resources.Resource, error) {
	find := func(kind, upstream string) (*resources.Resource, error) {
		binding := identity
		binding.Kind, binding.UpstreamID, binding.ParentID = kind, upstream, nil
		if storedAt == nil {
			return store.GetByUpstreamIncludingDeleted(ctx, binding)
		}
		return store.GetByUpstreamAsOf(ctx, binding, *storedAt)
	}
	return func(kind, upstream string) (*resources.Resource, error) {
		if store == nil {
			return nil, resources.ErrNotFound
		}
		resource, err := find(kind, upstream)
		if errors.Is(err, resources.ErrNotFound) && kind == resources.KindFile {
			return find(resources.KindStrictFile, upstream)
		}
		return resource, err
	}
}
