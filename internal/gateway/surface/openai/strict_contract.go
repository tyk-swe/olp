package openai

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

type strictBatchValidator struct {
	model     string
	provider  *routing.Provider
	route     *routing.Route
	connector connectors.Config
	wireModel string
	seen      map[string]struct{}
	endpoint  string
}

func newStrictBatchValidator(model string, provider *routing.Provider, route *routing.Route) *strictBatchValidator {
	// Capabilities are keyed by the catalog model. The native file goes
	// upstream unchanged and must name its bound deployment.
	connector := provider.Connector()
	return &strictBatchValidator{
		model:     model,
		provider:  provider,
		route:     route,
		connector: connector,
		wireModel: connector.Model(model),
		seen:      map[string]struct{}{},
	}
}

func strictStringField(parent oif.Value, name string) (string, bool) {
	field, ok := parent.Lookup(name)
	text, valid := field.Text()
	return text, ok && valid && text != ""
}

func (v *strictBatchValidator) Add(doc oif.Document) error {
	if len(v.seen) >= 50000 {
		return resources.ErrContract
	}
	if doc.Root().Kind() != oif.Object {
		return resources.ErrContract
	}
	custom, ok := strictStringField(doc.Root(), "custom_id")
	if !ok || len(custom) > 128 {
		return resources.ErrContract
	}
	if _, duplicate := v.seen[custom]; duplicate {
		return resources.ErrContract
	}
	v.seen[custom] = struct{}{}
	method, ok := strictStringField(doc.Root(), "method")
	if !ok || method != http.MethodPost {
		return resources.ErrContract
	}
	path, ok := strictStringField(doc.Root(), "url")
	if !ok {
		return resources.ErrContract
	}
	if v.endpoint == "" {
		classificationPath := v.connector.BatchLineEndpoint(path)
		if classificationPath != "/v1/chat/completions" &&
			classificationPath != "/v1/responses" &&
			classificationPath != "/v1/completions" &&
			classificationPath != "/v1/embeddings" &&
			classificationPath != "/v1/moderations" {
			return resources.ErrContract
		}
		operation := "generation"
		switch classificationPath {
		case "/v1/embeddings":
			operation = "embeddings"
		case "/v1/moderations":
			operation = "moderation"
		}
		profile, err := v.connector.Profile()
		if err != nil || !slices.Contains(v.route.Operations, operation) || !v.provider.Supports(v.model, operation, "openai", "unary") ||
			!v.connector.Supports(operation, "openai", "unary") ||
			classificationPath == "/v1/chat/completions" && profile.Dialect != "openai-chat" ||
			classificationPath == "/v1/responses" && profile.Dialect != "openai-responses" ||
			classificationPath == "/v1/completions" && profile.Dialect != "openai-chat" && profile.Dialect != "openai-completions" ||
			classificationPath == "/v1/embeddings" && profile.OperationDialect("embeddings") != "openai-embeddings" ||
			classificationPath == "/v1/moderations" && profile.OperationDialect("moderation") != "openai-moderation" {
			return resources.ErrContract
		}
		v.endpoint = path
	} else if path != v.endpoint {
		return resources.ErrContract
	}
	body, ok := doc.Root().Lookup("body")
	if !ok || body.Kind() != oif.Object {
		return resources.ErrContract
	}
	itemModel, ok := strictStringField(body, "model")
	if !ok || itemModel != v.wireModel {
		return resources.ErrContract
	}
	return nil
}

func (v *strictBatchValidator) Result() (string, int, error) {
	if len(v.seen) == 0 {
		return "", 0, resources.ErrContract
	}
	return v.endpoint, len(v.seen), nil
}

func (s surface) validateBatchInput(part *staging.Part, model string, provider *routing.Provider, route *routing.Route) (string, int, error) {
	opened, err := s.openSpool(part.Handle)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = opened.File.Close() }()
	scanner := bufio.NewScanner(opened.File)
	scanner.Buffer(make([]byte, 64<<10), batches.MaxLineBytes+2)
	validator := newStrictBatchValidator(model, provider, route)
	for scanner.Scan() {
		if len(scanner.Bytes()) > batches.MaxLineBytes {
			return "", 0, resources.ErrContract
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		doc, err := ingress.ParseObjectRequest(line, oif.Limits{MaxBytes: batches.MaxLineBytes})
		if err != nil {
			return "", 0, resources.ErrContract
		}
		if err := validator.Add(doc); err != nil {
			return "", 0, err
		}
	}
	if scanner.Err() != nil || opened.Artifact.ContentLength != part.Size || opened.Artifact.Digest != part.Digest {
		return "", 0, resources.ErrContract
	}
	return validator.Result()
}

func strictResult(body []byte, expectedID string) (oif.Document, string, error) {
	doc, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: resources.MaxContinuationBytes})
	if err != nil || doc.Root().Kind() != oif.Object {
		return oif.Document{}, "", resources.ErrContract
	}
	id, ok := doc.Root().Lookup("id")
	value, valid := id.Text()
	if !ok || !valid || value == "" || len(value) > 512 || expectedID != "" && value != expectedID {
		return oif.Document{}, "", resources.ErrContract
	}
	return doc, value, nil
}

func batchFileFields() [3]string {
	return [3]string{"input_file_id", "output_file_id", "error_file_id"}
}

func strictBatchResult(body []byte, expectedID string) (oif.Document, string, error) {
	doc, id, err := strictResult(body, expectedID)
	if err != nil {
		return oif.Document{}, "", err
	}
	status, ok := doc.Root().Lookup("status")
	state, valid := status.Text()
	if !ok || !valid || wire.BatchStageOf(state) == wire.BatchUnknown {
		return oif.Document{}, "", resources.ErrContract
	}
	for _, name := range batchFileFields() {
		field, present := doc.Root().Lookup(name)
		if !present || field.Kind() == oif.Null {
			continue
		}
		value, valid := field.Text()
		if !valid || value == "" || len(value) > 512 {
			return oif.Document{}, "", resources.ErrContract
		}
	}
	if counts, present := doc.Root().Lookup("request_counts"); present && counts.Kind() != oif.Null {
		if counts.Kind() != oif.Object {
			return oif.Document{}, "", resources.ErrContract
		}
		for _, name := range []string{"total", "completed", "failed"} {
			if value, present := counts.Lookup(name); present {
				number, err := strconv.ParseInt(value.Raw(), 10, 64)
				if err != nil || number < 0 {
					return oif.Document{}, "", resources.ErrContract
				}
			}
		}
	}
	return doc, id, nil
}

func strictBatchInputMatches(result oif.Document, effective []byte) bool {
	bound, err := oif.ParseJSON(effective, oif.Limits{AllowDuplicateKeys: true, MaxBytes: resources.MaxContinuationBytes})
	if err != nil || bound.Root().Kind() != oif.Object {
		return false
	}
	expected, present := bound.Root().Lookup("input_file_id")
	fileID, valid := expected.Text()
	if !present || !valid || fileID == "" {
		return false
	}
	if observed, present := result.Root().Lookup("input_file_id"); present && observed.Kind() != oif.Null {
		value, valid := observed.Text()
		return valid && value == fileID
	}
	return true
}

func durableProjection(result []byte, localID string, files map[string]string) ([]byte, error) {
	doc, _, err := strictResult(result, "")
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(localID)
	changes := []oif.Change{{Pointer: "/id", Value: string(encoded), Origin: oif.ResourceBinding, Reason: "owner-scoped provider resource"}}
	for field, mapped := range files {
		if _, present := doc.Root().Lookup(field); present {
			encoded, _ := json.Marshal(mapped)
			changes = append(changes, oif.Change{Pointer: "/" + field, Value: string(encoded), Origin: oif.ResourceBinding, Reason: "owner-scoped provider file"})
		}
	}
	out, err := oif.Apply(doc, changes)
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
