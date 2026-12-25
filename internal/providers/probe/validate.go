package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	connectortransport "github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/invoke"
)

func (p *Prober) ValidateCapability(ctx context.Context, t Target, model string, tuple connection.Capability) error {
	if !Probeable(t.Connection.Transport(), tuple) {
		return &Failure{Reason: CapabilityUnavailable, Detail: "This connector cannot probe the requested tuple."}
	}
	if retained.Operation(tuple.Operation) {
		return p.certifyRetained(ctx, t, model, tuple)
	}
	if t.Connection.Document().ProfileID == "gemini-interactions" && tuple.Operation == "generation" && tuple.Surface == "gemini" {
		return p.certifyGeminiInteraction(ctx, t, model, tuple.Mode)
	}
	if t.Connection.Document().ProfileID == "gemini-live" && tuple.Operation == "realtime" && tuple.Surface == "gemini" {
		return p.certifyGeminiLive(ctx, t, model)
	}
	if duplex.IsProfile(t.Connection.Document().ProfileID) && tuple.Operation == "realtime" && tuple.Surface == "native" {
		return p.certifyNativeDuplex(ctx, t, model)
	}
	if codec, ok := configuredOperation(t.Connection.Transport(), tuple.Operation); ok {
		return p.certifyOperation(ctx, t, model, tuple, codec)
	}
	switch {
	case tuple.Operation == "batch":
		return p.validateBatch(ctx, t)
	case tuple.Operation == "realtime" && tuple.Mode == "webrtc":
		return p.certifyWebRTC(ctx, t, model)
	case tuple.Operation == "realtime":
		return p.certifyRealtime(ctx, t, model)
	case tuple.Surface == "bedrock":
		return p.certifyBedrockIngress(ctx, t, model, tuple)
	}
	switch tuple.Operation {
	case "generation", "token_count", "embeddings", "moderation", "rerank":
	default:
		return p.certifyNativeMedia(ctx, t, model, tuple)
	}
	family, payload := probePayload(t, tuple)
	return p.validateFamily(ctx, t, model, tuple, family, payload)
}

func (p *Prober) validateBatch(ctx context.Context, t Target) error {
	if t.Connection.Document().ProfileID == "vertex-batch-prediction" {
		endpoint, err := t.Connection.Transport().VertexBatchJobsURL("", "")
		if err != nil {
			return err
		}
		resp, err := p.call(ctx, t, http.MethodGet, endpoint+"?pageSize=1", nil)
		if err != nil {
			return err
		}
		if resp.status != http.StatusOK {
			return statusError(t, resp.status, resp.header, resp.body)
		}
		if !validBatchListing(resp.body, "batchPredictionJobs", true) {
			return &Failure{Reason: ProviderProtocolError, Detail: "Vertex returned a malformed batch job list."}
		}
		return nil
	}
	if t.Connection.Document().ProfileID == "bedrock-batch-inference" {
		endpoint, err := connectortransport.Endpoints().BedrockBatchJobsURL(t.Connection.Transport(), "", "")
		if err != nil {
			return err
		}
		resp, err := p.call(ctx, t, http.MethodGet, endpoint+"?maxResults=1", nil)
		if err != nil {
			return err
		}
		if resp.status != http.StatusOK {
			return statusError(t, resp.status, resp.header, resp.body)
		}
		var listing struct {
			Jobs []json.RawMessage `json:"invocationJobSummaries"`
		}
		if json.Unmarshal(resp.body, &listing) != nil || listing.Jobs == nil {
			return &Failure{Reason: ProviderProtocolError, Detail: "Bedrock returned a malformed batch job list."}
		}
		return nil
	}
	type listingProbe struct {
		resource, array string
		query           url.Values
		header          http.Header
		optional        bool
	}
	probes := []listingProbe{
		{resource: "files", array: "data", query: url.Values{"limit": {"1"}}},
		{resource: "batches", array: "data", query: url.Values{"limit": {"1"}}},
	}
	adapter, _ := t.Connection.Transport().FilesBatchesAdapter()
	switch {
	case t.Connection.Document().Kind == connectors.KindAnthropic:
		probes[0].query.Set("beta", "true")
		probes[0].header = anthropicFilesBeta()
		probes[1].resource = "messages/batches"
	case t.Connection.Document().Kind == connectors.KindGemini:
		probes = []listingProbe{
			{resource: "files", array: "files", query: url.Values{"pageSize": {"1"}}, optional: true},
			{resource: "batches", array: "operations", query: url.Values{"pageSize": {"1"}}, optional: true},
		}
	case adapter == connectors.BatchMistral:
		probes[0].query = nil
		probes[1].resource, probes[1].query = "batch/jobs", url.Values{"page_size": {"1"}}
	case adapter == connectors.BatchTogether:
		probes = []listingProbe{{resource: "batches"}}
	}
	for _, probe := range probes {
		path, err := t.Connection.Transport().ResourceURL("", probe.resource, probe.query)
		if err != nil {
			return err
		}
		resp, err := p.do(ctx, t, request{method: http.MethodGet, path: path, header: probe.header})
		if err != nil {
			return err
		}
		status, data := resp.status, resp.body
		if status != http.StatusOK {
			return statusError(t, status, resp.header, data)
		}
		if !validBatchListing(data, probe.array, probe.optional) {
			return &Failure{Reason: ProviderProtocolError, Detail: "The upstream did not satisfy the batch listing contract."}
		}
	}
	return nil
}

func validBatchListing(data []byte, field string, optional bool) bool {
	array := json.RawMessage(data)
	if field != "" {
		var object map[string]json.RawMessage
		if json.Unmarshal(data, &object) != nil || object == nil {
			return false
		}
		var present bool
		array, present = object[field]
		if !present && optional {
			return true // Protobuf JSON omits empty repeated fields.
		}
	}
	var items []json.RawMessage
	return json.Unmarshal(array, &items) == nil && items != nil
}

func (p *Prober) certifyListedModel(ctx context.Context, t Target, model string) error {
	models, err := p.ListModels(ctx, t)
	if err != nil {
		return err
	}
	if slices.Contains(models, t.Connection.Transport().Model(model)) {
		return nil
	}
	return &Failure{Reason: ModelUnavailable, Detail: "The credential cannot discover the requested media model."}
}

func probePayload(t Target, tuple connection.Capability) (wire.Format, map[string]any) {
	family := wire.Chat
	payload := map[string]any{"model": "certification", "messages": []map[string]string{{"role": "user", "content": "Reply with OK."}}, "max_tokens": 16}
	switch tuple.Operation {
	case "token_count":
		family = wire.InputTokens
		payload = map[string]any{"model": "certification", "input": "Count these tokens."}
	case "embeddings":
		family = wire.Embeddings
		payload = map[string]any{"model": "certification", "input": "embedding probe"}
	case "moderation":
		family = wire.Moderation
		payload = map[string]any{"model": "certification", "input": "A friendly greeting."}
	case "rerank":
		family = wire.Rerank
		payload = map[string]any{"model": "certification", "query": "rerank probe", "documents": []string{"first document", "second document"}}
	}
	if tuple.Operation == "generation" && tuple.Surface == "openai" {
		profile, _ := t.Connection.Transport().Profile()
		switch profile.Dialect {
		case "openai-completions":
			return wire.Completions, map[string]any{"model": "certification", "prompt": "Reply with OK.", "max_tokens": 16, "stream": tuple.Mode == "streaming"}
		case "openai-responses":
			return wire.Responses, map[string]any{"model": "certification", "input": "Reply with OK.", "max_output_tokens": 16, "stream": tuple.Mode == "streaming"}
		}
	}
	if tuple.Surface == "anthropic" {
		family = wire.Anthropic
		if tuple.Operation == "token_count" {
			family = wire.AnthropicCount
			delete(payload, "input")
			payload["messages"] = []map[string]string{{"role": "user", "content": "Count these tokens."}}
			delete(payload, "max_tokens")
		}
	}
	if tuple.Surface == "gemini" {
		family = wire.Gemini
		if tuple.Operation == "token_count" {
			family = wire.GeminiCount
		}
		payload = map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []map[string]string{{"text": "Reply with OK."}}}}}
		if tuple.Operation == "generation" {
			payload["generationConfig"] = map[string]int{"maxOutputTokens": 16}
		}
	}
	if tuple.Surface == "native" {
		// A native generation dialect is probed in its own grammar.
		family, _ = t.Connection.Transport().TargetFamily(wire.Chat)
		payload = protocols.NativeGenerationProbe(family)
	}
	if tuple.Mode == "streaming" {
		if tuple.Surface == "gemini" {
			family = wire.GeminiStream
		} else {
			payload["stream"] = true
		}
	}
	return family, payload
}

func (p *Prober) validateFamily(ctx context.Context, t Target, model string, tuple connection.Capability, family wire.Format, payload map[string]any) error {
	data, _ := json.Marshal(payload)
	parsed, err := protocols.Parse(family, data, "certification")
	if err != nil {
		return err
	}
	transport := t.Connection.Transport()
	invocation, err := invoke.Prepare(parsed, transport, model, false)
	if err != nil {
		return err
	}
	body, encodedWire := invocation.Prepared.Document().Bytes(), invocation.Wire
	// A profile that forces streaming serves a non-streaming tuple through
	// the stream the gateway aggregates.
	aggregated := tuple.Mode != "streaming" && transport.ForcesStreaming()
	endpoint, err := connectortransport.Endpoints().URL(transport, encodedWire, model, tuple.Mode == "streaming" || aggregated)
	if err != nil {
		return err
	}
	resp, err := p.call(ctx, t, http.MethodPost, endpoint, transport.WrapRequest(body, model))
	if err != nil {
		return err
	}
	if resp.status != http.StatusOK {
		return statusError(t, resp.status, resp.header, resp.body)
	}
	data = resp.body
	switch {
	case tuple.Mode == "streaming":
		_, err = protocols.Stream(encodedWire, family, transport.StreamPayload(bytes.NewReader(data), bodyLimit), bodyLimit, "certification", func([]byte) error { return nil })
	case aggregated:
		var streamed *wire.Completion
		if streamed, err = openai.Aggregate(encodedWire, transport.StreamPayload(bytes.NewReader(data), bodyLimit), bodyLimit, bodyLimit); err == nil {
			_, err = protocols.DecodeRequest(encodedWire, family, streamed.Body, "certification", "", parsed)
		}
	default:
		_, err = protocols.DecodeRequest(encodedWire, family, transport.UnwrapResponse(data), "certification", protocols.EmbeddingEncoding(parsed, nil), parsed)
	}
	if err != nil {
		return &Failure{Reason: ProviderProtocolError, Detail: "The upstream did not satisfy the requested native codec contract."}
	}
	return nil
}
