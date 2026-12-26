package kernel

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestResponsesStatelessDefaultKeepsApprovalLocal(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	q := h.gateway.Inference.newInferenceRequest(httptest.NewRecorder(), req, wire.Responses, InferenceOptions{})
	q.x.Caller.authority = h.rt.keys[fullKey]
	body := []byte(`{"model":"team-chat","input":"hi","olp_approval":{"approved":true,"continuation_token":"local"}}`)
	parsed, failure := q.parse(body, oif.Document{})
	if failure != nil {
		t.Fatal(failure)
	}
	if failure := q.server.responsesStateGate(t.Context(), q.x, q.x.Caller.authority, parsed); failure != nil {
		t.Fatal(failure)
	}
	generation := q.x.model.generation
	if len(generation.approval) == 0 || len(generation.parsed.Field("olp_approval")) != 0 || string(generation.parsed.Field("store")) != "false" {
		t.Fatalf("approval=%s, provider input=%s", generation.approval, generation.parsed.OIF().Document().Raw())
	}
}

func makeUnaryResponsesBody(size int, text string) []byte {
	padding := ""
	if len(text) < size {
		padding = strings.Repeat("b", size-len(text))
	}
	return fmt.Appendf(nil, `{"id":"resp_up_1","object":"response","status":"completed","model":"gpt-4o","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":12,"output_tokens":24,"total_tokens":36}}`, text+padding)
}

func TestUnaryResponsesCarriesDocumentThroughPipeline(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	installTestGuardrail(t, h, guardrail.Output, guardrail.Redact, guardrails.Kind("builtin.regex"), `{"rules":[{"id":"secret","pattern":"SECRET-[0-9]+"}]}`)

	reqBody := []byte(`{"model":"team-chat","input":"hello"}`)
	parsedReq, err := protocols.Parse(wire.Responses, reqBody, "")
	if err != nil {
		t.Fatal(err)
	}
	codec := protocols.PrepareResponse(parsedReq, parsedReq, routeSlug, "")
	rawUpstream := makeUnaryResponsesBody(256, "hello SECRET-99 ")

	// 1. Native decode populates Completion.Document alongside Body while keeping Native immutable.
	native, err := codec.Native(rawUpstream)
	if err != nil {
		t.Fatalf("codec.Native failed: %v", err)
	}
	if !native.Document.Valid() {
		t.Fatalf("expected codec.Native to carry a valid oif.Document")
	}
	if native.Document.Raw() != string(native.Body) {
		t.Fatalf("expected carried document raw to match Completion.Body")
	}
	if origModel, _ := wire.FieldString(native.Native.Source().Root(), "model"); origModel != "gpt-4o" {
		t.Fatalf("expected Native.Source to remain immutable with model=gpt-4o, got %q", origModel)
	}
	if pubModel, _ := wire.FieldString(native.Document.Root(), "model"); pubModel != routeSlug {
		t.Fatalf("expected carried Document model=%q, got %q", routeSlug, pubModel)
	}

	// 2. attemptRun.inspect preserves and updates the carried oif.Document.
	route, ok := h.rt.release.Snapshot().FindRoute(routeSlug)
	if !ok {
		t.Fatal("route not found")
	}
	engine, err := guardrails.Compile(
		[]guardrails.Entry{{GuardrailID: "g1", RevisionID: "r1", Phase: guardrail.Output, Action: guardrail.Redact}},
		map[string]guardrails.Revision{"r1": {ID: "r1", Revision: 1, GuardrailID: "g1", ProjectID: "p1", Name: "g", Type: guardrails.Kind("builtin.regex"), Configuration: []byte(`{"rules":[{"id":"secret","pattern":"SECRET-[0-9]+"}]}`), TimeoutMS: 1000, OnError: guardrail.FailClosed}},
	)
	if err != nil {
		t.Fatal(err)
	}
	x := &Run{
		Identity: Identity{id: "req-1", startedAt: time.Now(), release: h.rt.release}.identify(wire.Responses, "", "", ""),
		Caller:   Principal{actor: "api_key", keyID: h.keyID},
	}
	x.Plan.Leg.Route = &route
	x.model.generation.parsed = parsedReq
	x.Accounting.guard.Engine = engine
	x.Accounting.guard.Context = t.Context()
	x.Accounting.facts = []events.AttemptFact{{ProviderID: "p1", TargetID: "t1", SlotID: "s1", UpstreamModel: "gpt-4o"}}

	run := attemptRun{server: &Executor{Config: h.gateway.Inference.Config}, ctx: t.Context(), x: x}
	reply, err := run.inspect(attemptSent{plan: attemptPlan{format: wire.Responses}}, attemptReply{completion: native}, nil)
	if err != nil {
		t.Fatalf("attemptRun.inspect failed: %v", err)
	}
	if !reply.completion.Document.Valid() {
		t.Fatalf("attemptRun.inspect dropped carried oif.Document")
	}
	if reply.completion.Document.Raw() != string(reply.completion.Body) {
		t.Fatalf("attemptRun.inspect document does not match updated body")
	}
	if strings.Contains(string(reply.completion.Body), "SECRET-99") {
		t.Fatalf("expected output guardrail to redact SECRET-99: %s", reply.completion.Body)
	}

	// 3. Settlement.mapStoredResponse preserves the carried oif.Document.
	storedBody, storedDoc, faultErr := h.gateway.Settle.mapStoredResponse(t.Context(), x, reply.completion.Body, reply.completion.Document)
	if faultErr != nil {
		t.Fatalf("mapStoredResponse failed: %+v", faultErr)
	}
	if !storedDoc.Valid() || storedDoc.Raw() != string(storedBody) {
		t.Fatalf("mapStoredResponse dropped carried oif.Document")
	}

	// 4. inferenceRequest.referenced preserves the carried oif.Document.
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	q := inferenceRequest{
		server: h.gateway.Inference,
		r:      req,
		x:      x,
		family: wire.Responses,
	}
	refBody, refDoc, faultErr := q.referenced(storedBody, storedDoc)
	if faultErr != nil {
		t.Fatalf("inferenceRequest.referenced failed: %+v", faultErr)
	}
	if !refDoc.Valid() || refDoc.Raw() != string(refBody) {
		t.Fatalf("inferenceRequest.referenced dropped carried oif.Document")
	}

	// 5. Cross-family projection clears carried oif.Document so downstream stages re-parse new bytes.
	chatReq, err := protocols.Parse(wire.Chat, []byte(`{"model":"team-chat","messages":[{"role":"user","content":"hi"}]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	crossCodec := protocols.PrepareResponse(parsedReq, chatReq, routeSlug, "")
	projected, err := crossCodec.ProjectDecoded(rawUpstream, native)
	if err != nil {
		t.Fatalf("cross-family ProjectDecoded failed: %v", err)
	}
	if projected.Document.Valid() {
		t.Fatalf("expected cross-family ProjectDecoded to clear carried oif.Document")
	}

	// 6. SetBody clears carried oif.Document.
	native.SetBody([]byte(`{"id":"replaced"}`))
	if native.Document.Valid() {
		t.Fatalf("expected SetBody to clear carried oif.Document")
	}
}

func BenchmarkUnaryResponsesPipeline(b *testing.B) {
	for _, size := range []int{4 << 10, 64 << 10} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			h := newHarnessWrapped(b, Config{}, func(next http.Handler) http.Handler { return next }, Options{Business: telemetry.NewBusinessMetrics(20000, nil)})
			// Configure the route to use Responses natively so it's a same-family unary Responses flow.
			h.republish(func(snapshot *routing.Snapshot, a, _ routing.Provider) {
				a.ProfileID = "compatible-responses"
				route := snapshot.Routes[routeSlug]
				route.Targets = route.Targets[:1]
				snapshot.Routes[routeSlug] = route
				snapshot.Providers[a.ID] = a
			})
			// Install a benign output guardrail so InspectOutput runs on every response.
			installTestGuardrail(b, h, guardrail.Output, guardrail.Redact, guardrails.Kind("builtin.regex"), `{"rules":[{"id":"secret","pattern":"NEVER_MATCH_SECRET_[0-9]+"}]}`)
			upstreamBody := makeUnaryResponsesBody(size, "hello clean response ")
			h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(upstreamBody)
			})
			reqBody := []byte(`{"model":"team-chat","input":"hello","store":false}`)
			b.ReportAllocs()
			for b.Loop() {
				resp := h.do(b.Context(), http.MethodPost, "/v1/responses", fullKey, reqBody, nil)
				_, err := io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusOK {
					b.Fatalf("status %d, err %v", resp.StatusCode, err)
				}
			}
		})
	}
}
