package refs_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	genrefs "github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func document(t *testing.T, raw string) oif.Document {
	t.Helper()
	parsed, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 1 << 16})
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return parsed
}

func named(refs []genrefs.Reference) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		out = append(out, ref.Pointer+" "+ref.Kind+" "+ref.ID)
	}
	return out
}

func owned(kind, upstream string) (string, error) {
	if !strings.HasPrefix(upstream, "provider-") {
		return "", resources.ErrNotFound
	}
	return kind + ":" + strings.TrimPrefix(upstream, "provider-"), nil
}

func same(t *testing.T, got []byte, want string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("result %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("expectation %s: %v", want, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestARequestNamesItsProviderResourcesOnlyAtTheDocumentedPositions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		family wire.Format
		body   string
		want   []string
	}{
		{"a chat request names none", wire.Chat, `{"conversation":"c1","messages":[{"role":"user","content":[{"type":"input_file","file_id":"f1"}]}]}`, []string{}},
		{"a conversation by name", wire.Responses, `{"conversation":"c1"}`, []string{"/conversation conversation c1"}},
		{"a conversation by object", wire.Responses, `{"conversation":{"id":"c1"}}`, []string{"/conversation/id conversation c1"}},
		{"no conversation", wire.Responses, `{"conversation":null,"input":"hello"}`, []string{}},
		{"files in a message", wire.Responses, `{"input":[{"role":"user","content":[{"type":"input_text","text":"file_id f0"},{"type":"input_file","file_id":"f1"},{"type":"input_image","file_id":"f2"}]}]}`,
			[]string{"/input/0/content/1/file_id file f1", "/input/0/content/2/file_id file f2"}},
		{"a file as a typed message", wire.Responses, `{"input":[{"type":"message","content":[{"type":"input_file","file_id":"f1"}]}]}`, []string{"/input/0/content/0/file_id file f1"}},
		{"a file part without a file", wire.Responses, `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/a.png"}]}]}`, []string{}},
		{"a file in a tool result", wire.Responses, `{"input":[{"type":"function_call_output","call_id":"1","output":[{"type":"input_file","file_id":"f1"}]},{"type":"computer_call_output","call_id":"2","output":{"type":"computer_screenshot","file_id":"f2"}},{"type":"custom_tool_call_output","call_id":"3","output":"file_id f3"}]}`,
			[]string{"/input/0/output/0/file_id file f1", "/input/1/output/file_id file f2"}},
		{"a file an unrelated item only mentions", wire.Responses, `{"input":[{"type":"function_call","call_id":"1","name":"read","arguments":"{\"file_id\":\"f1\"}","content":[{"type":"input_file","file_id":"f1"}]}]}`, []string{}},
		{"searched stores", wire.Responses, `{"tools":[{"type":"function","name":"read"},{"type":"file_search","vector_store_ids":["v1","v2"]}]}`,
			[]string{"/tools/1/vector_store_ids/0 vector_store v1", "/tools/1/vector_store_ids/1 vector_store v2"}},
		{"a context cache", wire.Gemini, `{"cachedContent":"cachedContents/c1","contents":[{"parts":[{"text":"hello"}]}]}`, []string{"/cachedContent context_cache cachedContents/c1"}},
		{"a context cache on a stream", wire.GeminiStream, `{"cachedContent":"c1"}`, []string{"/cachedContent context_cache c1"}},
		{"a file the caller hosts", wire.Gemini, `{"contents":[{"parts":[{"fileData":{"fileUri":"https://example.com/a.png"}}]}]}`, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs, err := genrefs.InRequest(document(t, tc.body), tc.family, false)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if got := named(refs); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProviderStateAllowsNativeFilesAndContainerCalls(t *testing.T) {
	for family, body := range map[wire.Format]string{
		wire.Responses: `{"tools":[{"type":"code_interpreter"}],"input":[{"type":"code_interpreter_call","id":"x"}]}`,
		wire.Gemini:    `{"contents":[{"parts":[{"fileData":{"fileUri":"gs://bucket/a"}}]}]}`,
	} {
		if _, err := genrefs.InRequest(document(t, body), family, true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestARequestIsRefusedForReferencesNoOwnershipContractCovers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		family wire.Format
		body   string
	}{
		{"a conversation without an identifier", wire.Responses, `{"conversation":{}}`},
		{"a conversation that is not a name", wire.Responses, `{"conversation":7}`},
		{"an empty file identifier", wire.Responses, `{"input":[{"role":"user","content":[{"type":"input_file","file_id":""}]}]}`},
		{"a file identifier that is not text", wire.Responses, `{"input":[{"role":"user","content":[{"type":"input_file","file_id":7}]}]}`},
		{"an item reference", wire.Responses, `{"input":[{"type":"item_reference","id":"i1"}]}`},
		{"an untyped item with an identifier", wire.Responses, `{"input":[{"id":"i1"}]}`},
		{"a container call in the input", wire.Responses, `{"input":[{"type":"code_interpreter_call","id":"x"}]}`},
		{"a container tool", wire.Responses, `{"tools":[{"type":"code_interpreter"}]}`},
		{"a file search without stores", wire.Responses, `{"tools":[{"type":"file_search"}]}`},
		{"a file search with no store named", wire.Responses, `{"tools":[{"type":"file_search","vector_store_ids":[]}]}`},
		{"a store that is not a name", wire.Responses, `{"tools":[{"type":"file_search","vector_store_ids":[7]}]}`},
		{"a provider file by name", wire.Gemini, `{"contents":[{"parts":[{"fileData":{"fileUri":"files/abc"}}]}]}`},
		{"a provider file by rooted name", wire.Gemini, `{"contents":[{"parts":[{"fileData":{"fileUri":"/files/abc"}}]}]}`},
		{"a provider file by address", wire.Gemini, `{"contents":[{"parts":[{"fileData":{"fileUri":"https://GenerativeLanguage.googleapis.com./v1beta/files/abc"}}]}]}`},
		{"a provider bucket", wire.Gemini, `{"contents":[{"parts":[{"fileData":{"fileUri":"GS://bucket/a"}}]}]}`},
		{"another provider bucket", wire.Gemini, `{"contents":[{"parts":[{"fileData":{"fileUri":"s3://bucket/a"}}]}]}`},
		{"a provider file in the system instruction", wire.Gemini, `{"systemInstruction":{"parts":[{"fileData":{"fileUri":"files/abc"}}]}}`},
		{"a context cache that is not a name", wire.Gemini, `{"cachedContent":{"name":"c1"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if refs, err := genrefs.InRequest(document(t, tc.body), tc.family, false); err == nil {
				t.Fatalf("accepted with %q", named(refs))
			}
		})
	}
}

func TestAResultShowsTheCallersOwnIdentifiersWhereverTheProviderNamedAResource(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"a whole response",
			`{"id":"provider-r","conversation":"provider-c","tools":[{"type":"function","name":"provider-x"},{"type":"file_search","vector_store_ids":["provider-v"]}],"output":[{"type":"file_search_call","results":[{"file_id":"provider-f","vector_store_id":"provider-v","text":"provider-t"}]},{"type":"message","content":[{"type":"output_text","text":"provider-t","annotations":[{"type":"file_citation","file_id":"provider-f"},{"type":"url_citation","file_id":"provider-u"}]}]},{"type":"function_call","arguments":"{\"file_id\":\"provider-a\"}"}]}`,
			`{"id":"provider-r","conversation":"conversation:c","tools":[{"type":"function","name":"provider-x"},{"type":"file_search","vector_store_ids":["vector_store:v"]}],"output":[{"type":"file_search_call","results":[{"file_id":"file:f","vector_store_id":"vector_store:v","text":"provider-t"}]},{"type":"message","content":[{"type":"output_text","text":"provider-t","annotations":[{"type":"file_citation","file_id":"file:f"},{"type":"url_citation","file_id":"provider-u"}]}]},{"type":"function_call","arguments":"{\"file_id\":\"provider-a\"}"}]}`},
		{"a conversation object", `{"conversation":{"id":"provider-c"}}`, `{"conversation":{"id":"conversation:c"}}`},
		{"a stream event carrying the response", `{"type":"response.completed","response":{"conversation":"provider-c","output":[]}}`, `{"type":"response.completed","response":{"conversation":"conversation:c","output":[]}}`},
		{"a stream event carrying an item", `{"type":"response.output_item.done","item":{"type":"file_search_call","results":[{"file_id":"provider-f"}]}}`, `{"type":"response.output_item.done","item":{"type":"file_search_call","results":[{"file_id":"file:f"}]}}`},
		{"a stream event carrying a part", `{"type":"response.content_part.done","part":{"type":"output_text","annotations":[{"type":"file_citation","file_id":"provider-f"}]}}`, `{"type":"response.content_part.done","part":{"type":"output_text","annotations":[{"type":"file_citation","file_id":"file:f"}]}}`},
		{"a stream event carrying an annotation", `{"type":"response.output_text.annotation.added","annotation":{"type":"file_citation","file_id":"provider-f"}}`, `{"type":"response.output_text.annotation.added","annotation":{"type":"file_citation","file_id":"file:f"}}`},
		{"nothing named", `{"output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}],"conversation":null}`, `{"output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}],"conversation":null}`},
		{"a citation without a file", `{"annotation":{"type":"file_citation","file_id":null}}`, `{"annotation":{"type":"file_citation","file_id":null}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projected, err := genrefs.ProjectBody([]byte(tc.body), oif.Limits{MaxBytes: 1 << 16}, owned, false)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			same(t, projected, tc.want)
		})
	}
}

func TestAResultIsRefusedWhenItNamesAResourceTheCallerDoesNotOwnOrAContainer(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"an unknown conversation", `{"conversation":"elsewhere"}`, resources.ErrNotFound},
		{"an unknown searched store", `{"tools":[{"type":"file_search","vector_store_ids":["elsewhere"]}]}`, resources.ErrNotFound},
		{"an unknown cited file", `{"output":[{"type":"message","content":[{"annotations":[{"type":"file_citation","file_id":"elsewhere"}]}]}]}`, resources.ErrNotFound},
		{"an unknown search result store", `{"output":[{"type":"file_search_call","results":[{"file_id":"provider-f","vector_store_id":"elsewhere"}]}]}`, resources.ErrNotFound},
		{"a conversation that is not a name", `{"conversation":7}`, resources.ErrContract},
		{"an empty cited file", `{"annotation":{"type":"file_citation","file_id":""}}`, resources.ErrContract},
		{"a container call", `{"item":{"type":"code_interpreter_call"}}`, resources.ErrContract},
		{"a container citation", `{"part":{"annotations":[{"type":"container_file_citation","file_id":"provider-f"}]}}`, resources.ErrContract},
		{"a container call inside the response of an event", `{"response":{"output":[{"type":"code_interpreter_call"}]}}`, resources.ErrContract},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := genrefs.ProjectBody([]byte(tc.body), oif.Limits{MaxBytes: 1 << 16}, owned, false); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAResourceResolvedToNoIdentifierIsTreatedAsNotOwned(t *testing.T) {
	unnamed := func(string, string) (string, error) { return "", nil }
	if _, err := genrefs.ProjectBody([]byte(`{"conversation":"provider-c"}`), oif.Limits{MaxBytes: 1 << 16}, unnamed, false); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("result: got %v", err)
	}
	items := document(t, `{"data":[{"type":"message","content":[{"type":"input_file","file_id":"provider-f"}]}]}`)
	refs, err := genrefs.InInputItems(items)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if _, err := genrefs.ProjectInputItems(items, refs, unnamed); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("input items: got %v", err)
	}
}

func TestStoredInputItemsShowTheCallersOwnFileIdentifiers(t *testing.T) {
	items := document(t, `{"object":"list","data":[{"type":"message","content":[{"type":"input_text","text":"provider-t"},{"type":"input_file","file_id":"provider-f"}]},{"type":"function_call_output","output":[{"type":"input_image","file_id":"provider-g"}]}]}`)
	refs, err := genrefs.InInputItems(items)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	projected, err := genrefs.ProjectInputItems(items, refs, owned)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	same(t, projected.Bytes(), `{"object":"list","data":[{"type":"message","content":[{"type":"input_text","text":"provider-t"},{"type":"input_file","file_id":"file:f"}]},{"type":"function_call_output","output":[{"type":"input_image","file_id":"file:g"}]}]}`)

	foreign := document(t, `{"data":[{"type":"message","content":[{"type":"input_file","file_id":"elsewhere"}]}]}`)
	refs, err = genrefs.InInputItems(foreign)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if _, err := genrefs.ProjectInputItems(foreign, refs, owned); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("a file the caller does not own: got %v", err)
	}
	for name, body := range map[string]string{"a list without items": `{"object":"list"}`, "items that are not a list": `{"data":{}}`, "a reply that is not an object": `[]`} {
		if _, err := genrefs.InInputItems(document(t, body)); !errors.Is(err, resources.ErrContract) {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	if _, err := genrefs.InInputItems(document(t, `{"data":[{"type":"item_reference","id":"i1"}]}`)); err == nil {
		t.Fatal("an item reference in stored input was accepted")
	}
}

func TestProjectFrameFastPathAndEscapedKeys(t *testing.T) {
	limits := oif.Limits{MaxBytes: 1 << 16}
	delta := []byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\\nworld\"}\n\n")
	got, err := genrefs.ProjectFrame(delta, limits, owned, false)
	if err != nil || string(got) != string(delta) {
		t.Fatalf("delta frame: got %q, err %v", got, err)
	}
	escaped := []byte("event: response.completed\ndata: {\"response\":{\"convers\\u0061tion\":\"provider-c\"}}\n\n")
	got, err = genrefs.ProjectFrame(escaped, limits, owned, false)
	if err != nil || !strings.Contains(string(got), `"conversation:c"`) {
		t.Fatalf("escaped conversation key was not projected: got %q, err %v", got, err)
	}
	escapedContainer := []byte("event: response.output_item.done\ndata: {\"item\":{\"type\":\"code_interpreter_\\u0063all\"}}\n\n")
	if got, err := genrefs.ProjectFrame(escapedContainer, limits, owned, true); err != nil || string(got) != string(escapedContainer) {
		t.Fatalf("authorized container frame = %s, %v", got, err)
	}
	if _, err := genrefs.ProjectFrame(escapedContainer, limits, owned, false); !errors.Is(err, resources.ErrContract) {
		t.Fatalf("escaped container call was not refused: err %v", err)
	}
}

func TestNativeResponseValidationAndProjection(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"id":"other"}`,
		`{"id":"up","object":"file"}`,
		`{"id":"up","status":"unknown"}`,
		`{"id":"up","status":"completed"}`,
		`{"id":"up","output":{}}`,
	} {
		if _, err := genrefs.ValidateNativeResponse(document(t, raw), "", "up"); !errors.Is(err, resources.ErrContract) {
			t.Fatal(raw, err)
		}
	}
	const raw = `{"response":{"id":"up","model":"private","previous_response_id":"parent","status":"completed","output":[{"id":"up"}]},"sequence_number":4}`
	source := document(t, raw)
	native, err := genrefs.ValidateNativeResponse(source, "/response", "up")
	if err != nil {
		t.Fatal(err)
	}
	projection := genrefs.ResponseProjection{UpstreamID: "up", LocalID: "local", Route: "public", PreviousUpstream: "wrong", PreviousLocal: "prior"}
	if _, err := native.Project(projection); !errors.Is(err, resources.ErrContract) {
		t.Fatal(err)
	}
	projection.PreviousUpstream = "parent"
	projected, err := native.Project(projection)
	if err != nil || source.Raw() != raw {
		t.Fatal(err, source.Raw())
	}
	same(t, projected.Bytes(), `{"response":{"id":"local","model":"public","previous_response_id":"prior","status":"completed","output":[{"id":"up"}]},"sequence_number":4}`)
	response, _ := source.Lookup("/response")
	transformed, err := projection.ProjectEvent(source, response, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, transformed.Bytes(), `{"response":{"id":"local","model":"private","previous_response_id":null,"status":"completed","output":[{"id":"up"}]},"sequence_number":4}`)
}

func TestFailedFrameRedaction(t *testing.T) {
	t.Parallel()
	var sensitive egress.Sensitive
	sensitive.Add("private-value")
	const prefix = "event: response.failed\ndata: "
	raw := prefix + `{"error":{"items":["private\u002dvalue","safe"]}}` + "\n\n"
	out, err := genrefs.RedactFailedResponseFrame([]byte(raw), sensitive)
	if err != nil || !strings.HasPrefix(string(out), prefix) || !strings.HasSuffix(string(out), "\n\n") {
		t.Fatal(string(out), err)
	}
	var payload struct{ Error struct{ Items []string } }
	if err := json.Unmarshal(out[len(prefix):], &payload); err != nil ||
		len(payload.Error.Items) != 2 ||
		strings.Contains(payload.Error.Items[0], "private-value") ||
		payload.Error.Items[1] != "safe" {
		t.Fatal(payload, err)
	}
	for _, frame := range []string{"id: private-value\n" + raw, prefix + `{"private-value":1}`, prefix + "[]", "data: {}"} {
		if result, err := genrefs.RedactFailedResponseFrame([]byte(frame), sensitive); err == nil || len(result) != 0 {
			t.Fatal(string(result), err)
		}
	}
}

func TestResponseStateBeforeStorage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field         string
		allow, strict bool
		code          string
	}{
		{`"store":true`, false, false, "policy_conflict"},
		{`"conversation":"c"`, false, false, "unsupported_stateful_reference"},
		{`"previous_response_id":"p"`, false, false, "unsupported_stateful_reference"},
		{`"background":true`, false, false, "unsupported_parameter"},
		{`"background":true,"store":false`, true, true, "state_carrier"},
		{`"input":"hi"`, true, true, "provider_state_unavailable"},
		{`"input":"hi"`, false, false, ""},
	} {
		parsed, err := wire.NewRequest(wire.Responses, "route", false, document(t, "{"+tc.field+"}"))
		if err != nil {
			t.Fatal(err)
		}
		caller := authority.Authority{Policy: authority.KeyPolicy{AllowProviderState: tc.allow}}
		state, e := new(genrefs.Service).ResponseState(t.Context(), &caller, parsed, tc.strict)
		if tc.code != "" {
			if e == nil || e.Code != tc.code || state.Retained {
				t.Fatal(tc, state, e)
			}
			continue
		}
		if e != nil ||
			state.Request == nil ||
			genrefs.StoreRequested(state.Request) ||
			!genrefs.StoreRequested(parsed) ||
			string(state.Request.Field("input")) != `"hi"` {
			t.Fatal(state, e)
		}
	}
}

func TestContinuationNegotiationAndStoredIdentity(t *testing.T) {
	t.Parallel()
	valid := genrefs.StoredContinuation{Version: interaction.ContinuationV1, Binding: "binding", Source: json.RawMessage(`{"messages":[]}`)}
	if _, err := genrefs.DecodeStoredContinuation([]byte(`{"version":"` + interaction.ContinuationV1 + `","binding":"binding"}`)); !errors.Is(err, resources.ErrContract) {
		t.Fatal(err)
	}
	for _, state := range []genrefs.StoredContinuation{
		valid,
		{Version: valid.Version, Source: valid.Source},
		{Version: "unknown", Binding: valid.Binding, Source: valid.Source},
	} {
		payload, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		got, err := genrefs.DecodeStoredContinuation(payload)
		if state.Binding == valid.Binding && state.Version == valid.Version && len(state.Source) > 0 {
			if err != nil || got.Binding != valid.Binding || string(got.Source) != string(valid.Source) {
				t.Fatal(got, err)
			}
		} else if !errors.Is(err, resources.ErrContract) {
			t.Fatal(state, err)
		}
	}
	req := genrefs.ContinuationRequest{
		Request: &wire.Request{Family: wire.Chat, Route: "r"},
		Headers: http.Header{},
		Snapshot: (&routing.Snapshot{
			Routes: map[string]routing.Route{"r": {Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}}},
		}).ReadOnly(),
	}
	service := new(genrefs.Service)
	if c, e := service.PrepareContinuation(t.Context(), req, nil); c != nil || e != nil {
		t.Fatal(c, e)
	}
	req.Headers.Set(genrefs.ContinuationHeader, interaction.ContinuationV1)
	for _, submissions := range [][]string{nil, {"submission"}, {"submission", "duplicate"}} {
		req.Headers[http.CanonicalHeaderKey("X-OLP-Submission-ID")] = submissions
		if c, e := service.PrepareContinuation(t.Context(), req, nil); c != nil || e == nil || e.Code != "state_carrier" {
			t.Fatal(c, e)
		}
	}
	req.Headers.Set("X-OLP-Submission-ID", "submission")
	req.Snapshot = (&routing.Snapshot{Routes: map[string]routing.Route{"r": {Slug: "r", Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}}}}).ReadOnly()
	req.Authority = &authority.Authority{Policy: authority.KeyPolicy{Scopes: []string{"inference"}}}
	installed := genrefs.New(nil, nil, nil, nil, time.Now, nil, 4096, 4096)
	if _, e := installed.PrepareContinuation(t.Context(), req, nil); e == nil || e.Code != "policy_conflict" {
		t.Fatal(e)
	}
	req.Authority.Policy.AllowProviderState = true
	if _, e := installed.PrepareContinuation(t.Context(), req, nil); e == nil || e.Code != "provider_state_unavailable" {
		t.Fatal(e)
	}
}

func TestPriorResponseBindsDestinationToServingIdentity(t *testing.T) {
	t.Parallel()
	service := genrefs.New(&resources.Store{}, nil, nil, nil, time.Now, nil, 4096, 4096)
	doc := document(t, `{"previous_response_id":"parent","input":"next"}`)
	parsed, err := wire.NewRequest(wire.Responses, "route", false, doc)
	if err != nil {
		t.Fatal(err)
	}
	pin := &resources.Resource{Kind: resources.KindStrictResponse, UpstreamID: "parent", SlotID: "slot"}
	provider := routing.Provider{ID: "p", RevisionID: "rev"}
	req := genrefs.GenerationRequest{Parsed: parsed, Pin: pin, AllowProviderState: true}
	bindings, e := service.Bind(t.Context(), req, func(_ context.Context, r *resources.Resource, _ *genrefs.DurableDocument) (genrefs.GenerationTarget, *fault.Error) {
		if r.UpstreamID != "parent" {
			t.Fatal(r)
		}
		return genrefs.GenerationTarget{Provider: provider, Model: "model"}, nil
	})
	if e != nil || bindings == nil || bindings.Slot != pin.SlotID {
		t.Fatal(bindings, e)
	}
	if err := bindings.CheckDestination(&provider, "model", wire.Responses, doc, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model  string
		family wire.Format
		source oif.Document
	}{
		{"other", wire.Responses, doc},
		{"model", wire.Chat, doc},
		{"model", wire.Responses, document(t, `{"input":"next"}`)},
		{"model", wire.Responses, document(t, `{"previous_response_id":"other"}`)},
		{"model", wire.Responses, document(t, `{"previous_response_id":"parent","conversation":"other"}`)},
	} {
		var incompatible *oif.Incompatibility
		if err := bindings.CheckDestination(&provider, tc.model, tc.family, tc.source, true); !errors.As(err, &incompatible) || incompatible.Code != "resource_affinity" {
			t.Fatal(tc.source.Raw(), err)
		}
	}
}
