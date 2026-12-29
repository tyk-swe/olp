package code

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
)

func upstreamFormat(endpoint adapter.Endpoint) wire.Format {
	if endpoint.Target.Gemini() {
		return wire.Gemini
	}
	return codeFamily(endpoint.Protocol)
}

func codeTranslate(a *codeAttempt, r *http.Request, client wire.Format, body []byte) (codePayload, error) {
	refused := code.Refuse(422, "code_translation_unsupported_semantics")
	target := upstreamFormat(a.endpoint)
	if !portableTranslationRequest(r, client) {
		return codePayload{}, refused
	}
	parsed, parseErr := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: max(codewire.MaxBody, len(body))})
	if parseErr != nil {
		return codePayload{}, refused
	}
	doc, portable := portableTools(parsed, client, target)
	if !portable {
		return codePayload{}, refused
	}
	changes, ok := clientFieldChanges(doc, client, target)
	if !ok {
		return codePayload{}, refused
	}
	custom, customErr := customToolRequest(doc, client, target)
	if customErr != nil {
		return codePayload{}, refused
	}
	prepared, applyErr := oif.Apply(doc, slices.Concat(changes, custom.changes))
	if applyErr != nil {
		return codePayload{}, refused
	}
	// Keep the transport cap on caller edits, then use the protocol codec's
	// normal transformation limit for the translated and restored envelopes.
	prepared, applyErr = prepared.WithDefaultByteLimit()
	if applyErr != nil {
		return codePayload{}, refused
	}
	request, requestErr := protocols.ParseDocumentForModel(client, prepared, a.model)
	if requestErr != nil {
		return codePayload{}, refused
	}
	kind, vendor := targetCodec(target)
	policy := protocols.ReasoningPolicy{Approximate: true, DefaultSummary: a.adapter == code.AdapterCodex || a.adapter == code.AdapterAntigravity || protocols.SupportsReasoningSummary(a.config.Options.Models[a.model])}
	encoded, _, encodeErr := protocols.PrepareTargetWithPolicy(request, target, kind, vendor, a.model, targetDefaults(a, request, target), false, policy)
	if encodeErr != nil {
		return codePayload{}, refused
	}
	var d reasoning.Digester
	if a.forwarder != nil {
		d = a.forwarder.digester
	}
	binding := a.permit.Binding
	owner := reasoning.Owner{
		Route: binding.RouteID, Key: binding.APIKeyID, EndUser: a.permit.Authority.EndUserDigest,
		Account: a.permit.Account.ID, Vendor: string(a.adapter), Client: client, Upstream: target, Project: a.auth.ProjectID,
		Serving: oif.ServingIdentity{Model: a.model, ProviderID: a.permit.Account.ProviderID, PrincipalID: a.permit.Account.Principal},
	}
	restored, session, restoreErr := reasoning.Prepare(d, owner, parsed, encoded.Document(), r.Header, max(codewire.MaxBody, len(body)), func(reason string) {
		if a.forwarder != nil {
			a.forwarder.business.ReasoningDropped(binding.RouteID, reason)
		}
	})
	if restoreErr != nil {
		return codePayload{}, refused
	}
	envelope, query, envelopeErr := upstreamEnvelope(a, request, target, restored)
	if envelopeErr != nil {
		return codePayload{}, refused
	}
	return codePayload{
		body: envelope, query: query, stream: request.Stream, translated: true,
		includeUsage: request.IncludeUsage, customTools: custom.names,
		replay: session, caller: request,
	}, nil
}

func portableTranslationRequest(r *http.Request, client wire.Format) bool {
	return len(r.Trailer) == 0 && len(r.Header.Values("X-Codex-Turn-State")) == 0 && (client != wire.Chat || len(r.Header.Values("OpenAI-Beta")) == 0)
}

var transportFields = map[wire.Format][]string{
	wire.Anthropic: {"/service_tier", "/context_management"},
	wire.Chat:      {"/service_tier", "/store", "/metadata", "/user", "/safety_identifier", "/prompt_cache_key", "/prompt_cache_retention"},
	wire.Responses: {"/stream_options", "/service_tier", "/store", "/include", "/client_metadata", "/metadata", "/user", "/safety_identifier", "/prompt_cache_key", "/prompt_cache_retention"},
}

var portableResponsesTools = []string{"function", "custom"}

func portableTools(doc oif.Document, client, target wire.Format) (oif.Document, bool) {
	if client == wire.Anthropic && target != wire.Anthropic {
		return portableAnthropicTools(doc)
	}
	if client != wire.Responses || target == wire.Responses {
		return doc, true
	}
	choice, _ := doc.Lookup("/tool_choice")
	chosen := wire.StringValue(wire.Field(choice, "type"))
	if choice.Kind() == oif.Object && chosen != "allowed_tools" && !slices.Contains(portableResponsesTools, chosen) {
		return doc, false
	}
	tools, present := doc.Lookup("/tools")
	declarations := tools.Elements()
	kept := slices.DeleteFunc(slices.Clone(declarations), func(tool oif.Value) bool {
		return !slices.Contains(portableResponsesTools, wire.StringValue(wire.Field(tool, "type")))
	})
	if !present || len(kept) == len(declarations) {
		return doc, true
	}
	if len(kept) == 0 && choice.Raw() == `"required"` {
		return doc, false
	}
	return applyPortableTools(doc, kept)
}

func portableAnthropicTools(doc oif.Document) (oif.Document, bool) {
	tools, present := doc.Lookup("/tools")
	if !present {
		return doc, true
	}
	declarations := tools.Elements()
	kept := slices.DeleteFunc(slices.Clone(declarations), func(tool oif.Value) bool {
		value, hasType := tool.Lookup("type")
		if !hasType || value.Kind() == oif.Null {
			return false
		}
		kind, _ := value.Text()
		return kind != "custom"
	})
	if len(kept) == len(declarations) {
		return doc, true
	}
	choice, _ := doc.Lookup("/tool_choice")
	if len(kept) == 0 && wire.StringValue(wire.Field(choice, "type")) == "any" {
		return doc, false
	}
	return applyPortableTools(doc, kept)
}

func applyPortableTools(doc oif.Document, kept []oif.Value) (oif.Document, bool) {
	raw := "[" + strings.Join(slices.Collect(func(yield func(string) bool) {
		for _, tool := range kept {
			if !yield(tool.Raw()) {
				return
			}
		}
	}), ",") + "]"
	offered, err := oif.Apply(doc, []oif.Change{{Pointer: "/tools", Value: raw, Origin: oif.TransformedMapping, Reason: "code translation hosted tools"}})
	return offered, err == nil
}

func clientFieldChanges(doc oif.Document, client, target wire.Format) ([]oif.Change, bool) {
	for _, path := range []string{"/previous_response_id", "/conversation"} {
		if _, present := doc.Lookup(path); present {
			return nil, false
		}
	}
	if candidates, present := doc.Lookup("/n"); present && candidates.Kind() != oif.Null && candidates.Raw() != "1" {
		if n, ok := wire.Count(candidates); client != wire.Chat || !ok || n != 1 {
			return nil, false
		}
	}
	tools, _ := doc.Lookup("/tools")
	elements := tools.Elements()
	return slices.Collect(func(yield func(oif.Change) bool) {
		for _, path := range transportFields[client] {
			if _, present := doc.Lookup(path); present && !yield(removeClientField(path)) {
				return
			}
		}
		for _, field := range []struct {
			path   string
			remove bool
		}{
			{"/text/verbosity", client == wire.Responses && target != wire.Responses},
			{"/parallel_tool_calls", target == wire.Gemini && client != wire.Anthropic},
			{"/tool_choice/disable_parallel_tool_use", target == wire.Gemini && client == wire.Anthropic},
			{"/n", client == wire.Chat && target != wire.Chat},
		} {
			if !field.remove {
				continue
			}
			if _, present := doc.Lookup(field.path); present && !yield(removeClientField(field.path)) {
				return
			}
		}
		if client != wire.Anthropic {
			return
		}
		for i, tool := range elements {
			value, present := tool.Lookup("type")
			kind, _ := value.Text()
			if present && (kind == "custom" || value.Kind() == oif.Null) && !yield(removeClientField(fmt.Sprintf("/tools/%d/type", i))) {
				return
			}
		}
	}), true
}

func removeClientField(path string) oif.Change {
	return oif.Change{Pointer: path, Remove: true, Origin: oif.TransformedMapping, Reason: "code translation client field"}
}

func mappedField(path, value string) oif.Change {
	return oif.Change{Pointer: path, Value: value, Origin: oif.TransformedMapping, Reason: "code upstream representation"}
}

type customRequestFields struct {
	names   []string
	changes []oif.Change
}

func customToolRequest(doc oif.Document, client, target wire.Format) (customRequestFields, error) {
	if client != wire.Responses || target == wire.Responses {
		return customRequestFields{}, nil
	}
	tools, _ := doc.Lookup("/tools")
	declarations := tools.Elements()
	names := slices.Compact(slices.Sorted(func(yield func(string) bool) {
		for _, tool := range declarations {
			if wire.StringValue(wire.Field(tool, "type")) == "custom" && !yield(wire.StringValue(wire.Field(tool, "name"))) {
				return
			}
		}
	}))
	definitions := slices.Collect(func(yield func(oif.Change) bool) {
		for i, tool := range declarations {
			if wire.StringValue(wire.Field(tool, "type")) != "custom" {
				continue
			}
			path := fmt.Sprintf("/tools/%d", i)
			if !yield(mappedField(path+"/type", `"function"`)) || !yield(mappedField(path+"/parameters", customParameters(wire.Field(tool, "format")))) {
				return
			}
			if _, ok := tool.Lookup("format"); ok && !yield(removeClientField(path+"/format")) {
				return
			}
		}
		choice, _ := doc.Lookup("/tool_choice")
		if wire.StringValue(wire.Field(choice, "type")) == "custom" && slices.Contains(names, wire.StringValue(wire.Field(choice, "name"))) {
			yield(mappedField("/tool_choice/type", `"function"`))
		}
	})
	input, _ := doc.Lookup("/input")
	items := input.Elements()
	history := make([][]oif.Change, len(items))
	for i, item := range items {
		path := fmt.Sprintf("/input/%d", i)
		switch wire.StringValue(wire.Field(item, "type")) {
		case "custom_tool_call":
			raw := wire.Field(item, "input")
			if raw.Kind() != oif.String {
				return customRequestFields{}, fmt.Errorf("custom tool input must be a string")
			}
			history[i] = []oif.Change{mappedField(path+"/type", `"function_call"`), mappedField(path+"/arguments", wire.QuoteJSON(`{"input":`+raw.Raw()+`}`)), removeClientField(path + "/input")}
		case "custom_tool_call_output":
			history[i] = []oif.Change{mappedField(path+"/type", `"function_call_output"`)}
		}
	}
	return customRequestFields{names: names, changes: slices.Concat(definitions, slices.Concat(history...))}, nil
}

func customParameters(format oif.Value) string {
	description := func() string {
		if wire.StringValue(wire.Field(format, "type")) != "grammar" {
			return "Raw text input."
		}
		return "Raw input in the " + wire.StringValue(wire.Field(format, "syntax")) + " grammar below, not JSON-escaped beyond normal string escaping.\n" + wire.StringValue(wire.Field(format, "definition"))
	}()
	return `{"type":"object","properties":{"input":{"type":"string","description":` + wire.QuoteJSON(description) + `}},"required":["input"],"additionalProperties":false}`
}
