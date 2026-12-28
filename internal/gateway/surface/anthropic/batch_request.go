package anthropic

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/resources"
)

func isValidCustomID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func commonModelFromDoc(source oif.Document) (string, bool) {
	if source.Root().Kind() != oif.Object {
		return "", false
	}
	requests, ok := source.Root().Lookup("requests")
	if !ok || requests.Kind() != oif.Array || requests.Len() == 0 {
		return "", false
	}
	var common string
	for i := range requests.Len() {
		item := requests.Elem(i)
		if item.Kind() != oif.Object {
			return "", false
		}
		params, ok := item.Lookup("params")
		if !ok || params.Kind() != oif.Object {
			return "", false
		}
		modelVal, ok := params.Lookup("model")
		if !ok || modelVal.Kind() != oif.String {
			return "", false
		}
		model, ok := modelVal.Chars()
		if !ok || model == "" {
			return "", false
		}
		if i == 0 {
			common = model
		} else if model != common {
			return "", false
		}
	}
	return strings.Clone(common), common != ""
}

type byteSpan struct {
	start, end int
}

type fileRefSpan struct {
	start, end int
	id         string
}

type bytePatch struct {
	start, end  int
	replacement []byte
}

type parsedBatchRequest struct {
	source      oif.Document
	requests    oif.Value
	itemCount   int
	itemModels  []string
	modelSpans  []byteSpan
	fileIDs     []string
	fileSpans   []fileRefSpan
	itemPatches []bytePatch
}

func parseBatchRequest(source oif.Document, routeSlug string) (*parsedBatchRequest, *fault.Error) {
	if !source.Valid() || source.Root().Kind() != oif.Object {
		return nil, fault.InvalidRequest("invalid_request", "The request body must be a JSON object containing requests.", nil)
	}
	requestsValue, present := source.Root().Lookup("requests")
	count := requestsValue.Len()
	if !present || requestsValue.Kind() != oif.Array || count < 1 || count > 100000 {
		return nil, fault.InvalidRequest("invalid_request", "requests must contain between 1 and 100000 entries.", nil)
	}
	seen := make(map[string]struct{}, count)
	itemModels := make([]string, 0, count)
	modelSpans := make([]byteSpan, 0, count)
	var seenFiles map[string]struct{}
	var fileIDs []string
	var fileSpans []fileRefSpan
	var itemPatches []bytePatch
	model := routeSlug
	for i := range count {
		elem := requestsValue.Elem(i)
		if elem.Kind() != oif.Object {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d] must be an object containing custom_id and params.", i), nil)
		}
		customIDVal, hasCustomID := elem.Lookup("custom_id")
		paramsVal, hasParams := elem.Lookup("params")
		if !hasCustomID || !hasParams {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d] must contain custom_id and params.", i), nil)
		}
		cid, ok := customIDVal.Chars()
		if !ok || !isValidCustomID(cid) {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].custom_id is invalid.", i), nil)
		}
		if _, exists := seen[cid]; exists {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].custom_id is duplicated.", i), nil)
		}
		seen[cid] = struct{}{}
		if paramsVal.Kind() != oif.Object {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].params must be an object.", i), nil)
		}
		if elem.Len() > 2 {
			// Forward only custom_id and params. Keep the original params span
			// intact so model and file bindings still apply inside it.
			start, end := elem.Bounds()
			paramsStart, paramsEnd := paramsVal.Bounds()
			itemPatches = append(itemPatches,
				bytePatch{start: start, end: paramsStart, replacement: []byte(`{"custom_id":` + customIDVal.Raw() + `,"params":`)},
				bytePatch{start: paramsEnd, end: end, replacement: []byte("}")},
			)
		}
		if stream, ok := paramsVal.Lookup("stream"); ok && stream.Raw() == "true" {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].params.stream is unsupported.", i), nil)
		}
		modelVal, hasModel := paramsVal.Lookup("model")
		requestModel, _ := modelVal.Chars()
		if err := protocols.ValidateAnthropicValue(wire.Anthropic, paramsVal); err != nil {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].params is invalid.", i), nil)
		}
		if routeSlug == "" {
			if !hasModel || requestModel == "" || (i > 0 && model != requestModel) {
				return nil, fault.InvalidRequest("invalid_request", "A single common params.model or X-OLP-Route is required.", nil)
			}
			model = requestModel
		}
		if requestModel == "" {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].params.model does not match the route.", i), nil)
		}
		refErr := visitFileSourcesValue(paramsVal, func(id string, fileIDVal oif.Value) error {
			start, end := fileIDVal.Bounds()
			fileSpans = append(fileSpans, fileRefSpan{start: start, end: end, id: id})
			if seenFiles == nil {
				seenFiles = make(map[string]struct{})
			}
			if _, exists := seenFiles[id]; !exists {
				seenFiles[id] = struct{}{}
				fileIDs = append(fileIDs, id)
			}
			return nil
		})
		if refErr != nil {
			return nil, fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].params contains an invalid file source.", i), nil)
		}
		modelStart, modelEnd := modelVal.Bounds()
		modelSpans = append(modelSpans, byteSpan{start: modelStart, end: modelEnd})
		itemModels = append(itemModels, requestModel)
	}
	return &parsedBatchRequest{
		source:      source,
		requests:    requestsValue,
		itemCount:   count,
		itemModels:  itemModels,
		modelSpans:  modelSpans,
		fileIDs:     fileIDs,
		fileSpans:   fileSpans,
		itemPatches: itemPatches,
	}, nil
}

func (b *parsedBatchRequest) verifyModels(routeSlug, targetModel string) *fault.Error {
	for i, requestModel := range b.itemModels {
		if requestModel == "" || (targetModel != "" && requestModel != routeSlug && requestModel != targetModel) {
			return fault.InvalidRequest("invalid_request", fmt.Sprintf("requests[%d].params.model does not match the route.", i), nil)
		}
	}
	return nil
}

func (b *parsedBatchRequest) splice(boundModel string, files []*resources.Resource) ([]byte, *fault.Error) {
	raw := b.source.Raw()
	arrStart, arrEnd := b.requests.Bounds()
	var boundModelJSON []byte
	if boundModel != "" {
		var err error
		boundModelJSON, err = json.Marshal(boundModel)
		if err != nil {
			return nil, fault.InvalidRequest("invalid_request", "Every request params must be an object.", nil)
		}
	}
	var fileReplacements map[string][]byte
	if len(b.fileSpans) > 0 {
		fileReplacements = make(map[string][]byte, len(files))
		for _, file := range files {
			encoded, err := json.Marshal(file.UpstreamID)
			if err != nil {
				return nil, fault.InvalidRequest("invalid_request", "A referenced file could not be bound.", nil)
			}
			fileReplacements[file.ID] = encoded
		}
	}
	patchCount := len(b.fileSpans) + len(b.itemPatches)
	if boundModel != "" {
		patchCount += len(b.modelSpans)
	}
	patches := make([]bytePatch, 0, patchCount)
	patches = append(patches, b.itemPatches...)
	if boundModel != "" {
		for _, span := range b.modelSpans {
			patches = append(patches, bytePatch{start: span.start, end: span.end, replacement: boundModelJSON})
		}
	}
	for _, span := range b.fileSpans {
		replacement, ok := fileReplacements[span.id]
		if !ok {
			return nil, fault.InvalidRequest("invalid_request", "A referenced file could not be bound.", nil)
		}
		patches = append(patches, bytePatch{start: span.start, end: span.end, replacement: replacement})
	}
	if len(patches) > 1 {
		slices.SortFunc(patches, func(a, b bytePatch) int {
			if a.start != b.start {
				return cmp.Compare(a.start, b.start)
			}
			return cmp.Compare(a.end, b.end)
		})
	}
	const prefix = `{"requests":`
	const suffix = `}`
	outLen := len(prefix) + (arrEnd - arrStart) + len(suffix)
	cursor := arrStart
	for _, p := range patches {
		if p.start < cursor || p.start > p.end || p.end > arrEnd {
			return nil, fault.InvalidRequest("invalid_request", "A referenced file could not be bound.", nil)
		}
		outLen += len(p.replacement) - (p.end - p.start)
		cursor = p.end
	}
	out := make([]byte, 0, outLen)
	out = append(out, prefix...)
	cursor = arrStart
	for _, p := range patches {
		out = append(out, raw[cursor:p.start]...)
		out = append(out, p.replacement...)
		cursor = p.end
	}
	out = append(out, raw[cursor:arrEnd]...)
	out = append(out, suffix...)
	return out, nil
}

type batchView struct {
	body       []byte
	upstreamID string
	state      string
	metadata   json.RawMessage
}

var errMalformedBatch = errors.New("malformed Anthropic batch")

func projectBatch(body []byte, localID, origin, model string) (batchView, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || object == nil {
		return batchView{}, errMalformedBatch
	}
	var fields struct {
		ID               string  `json:"id"`
		ProcessingStatus string  `json:"processing_status"`
		ResultsURL       *string `json:"results_url"`
	}
	if json.Unmarshal(body, &fields) != nil || fields.ID == "" || len(fields.ID) > 512 {
		return batchView{}, errMalformedBatch
	}
	if fields.ResultsURL != nil {
		if _, err := url.Parse(*fields.ResultsURL); err != nil {
			return batchView{}, errMalformedBatch
		}
	}
	projected := maps.Clone(object)
	projected["id"] = kernel.MustJSON(localID)
	if fields.ResultsURL != nil {
		projected["results_url"] = kernel.MustJSON(origin + "/anthropic/v1/messages/batches/" + url.PathEscape(localID) + "/results")
	}
	stored := maps.Clone(projected)
	delete(stored, "id")
	stored["upstream_model"] = kernel.MustJSON(model)
	return batchView{body: kernel.MustJSON(projected), upstreamID: fields.ID, state: fields.ProcessingStatus, metadata: kernel.MustJSON(stored)}, nil
}
