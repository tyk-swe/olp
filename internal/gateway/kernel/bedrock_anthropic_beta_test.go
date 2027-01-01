package kernel

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func configureBedrockAnthropicRoute(t *testing.T, h *harness, strict bool, operations []string, profileBeta string) {
	t.Helper()
	awsCred := []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"TESTBEDROCKSECRET123456"}`)
	configure := func(snapshot *routing.Snapshot) {
		for id, provider := range snapshot.Providers {
			provider.Kind = connectors.KindBedrock
			provider.VendorID = "bedrock"
			provider.ProfileID = "bedrock-anthropic-invoke"
			provider.ProfileRevision = connectors.ProfileRevision
			provider.AuthMode = connectors.AuthStatic
			provider.CloudRegion = "us-east-1"
			if profileBeta != "" {
				provider.Options.SemanticHeaders = map[string]string{"Anthropic-Beta": profileBeta}
			}
			provider.Capabilities = []routing.Capability{
				{Model: modelA, Operation: "generation", Surface: "anthropic", Mode: "unary"},
				{Model: modelA, Operation: "bedrock_invoke", Surface: "bedrock", Mode: "unary"},
			}
			snapshot.Providers[id] = provider
		}
		route := snapshot.Routes[routeSlug]
		route.Operations = operations
		route.Targets = route.Targets[:1]
		if strict {
			route.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
		} else {
			route.Fidelity = routing.RouteFidelity{Mode: routing.FidelityTransformed}
		}
		snapshot.Routes[routeSlug] = route
	}
	if strict {
		strictRelease(t, h, configure)
	} else {
		h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
			configure(s)
		})
	}
	// Replace credentials with valid static AWS credentials for Bedrock signing.
	current := h.rt.Release()
	creds := map[string][]byte{}
	for _, provider := range current.Snapshot().Providers() {
		for _, slot := range provider.Slots {
			creds[*slot.CredentialID] = awsCred
		}
	}
	updated, err := release.NewRelease(current.ID, current.Sequence+1, current.Snapshot().Clone(), creds)
	if err != nil {
		t.Fatal(err)
	}
	h.rt.mu.Lock()
	h.rt.release = updated
	h.rt.mu.Unlock()
}

func TestBedrockAnthropicBetaMapping(t *testing.T) {
	t.Parallel()

	anthropicReply := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-3-7-sonnet","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}

	t.Run("strict route maps caller and operator Anthropic-Beta into body and strips HTTP header", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureBedrockAnthropicRoute(t, h, true, []string{"generation"}, "profile-beta,shared-beta")

		var gotHeader http.Header
		var gotBody map[string]any
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Clone()
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
			anthropicReply(w, r)
		})

		reqBody := []byte(`{"model":"` + routeSlug + `","max_tokens":16,"anthropic_beta":["body-beta","shared-beta"],"messages":[{"role":"user","content":"hi"}]}`)
		resp := h.do(t.Context(), http.MethodPost, "/anthropic/v1/messages", fullKey, reqBody, map[string]string{
			"Anthropic-Version": "2023-06-01",
			"Anthropic-Beta":    "shared-beta,caller-beta",
		})
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, body = %s", resp.StatusCode, data)
		}
		if got := gotHeader.Get("Anthropic-Beta"); got != "" {
			t.Fatalf("outbound HTTP request leaked Anthropic-Beta header: %q", got)
		}
		want := []any{"body-beta", "shared-beta", "profile-beta", "caller-beta"}
		gotBeta, _ := gotBody["anthropic_beta"].([]any)
		if !slices.Equal(gotBeta, want) {
			t.Fatalf("outbound anthropic_beta = %#v, want %#v", gotBody["anthropic_beta"], want)
		}
		if gotBody["anthropic_version"] != "bedrock-2023-05-31" {
			t.Fatalf("outbound anthropic_version = %#v", gotBody["anthropic_version"])
		}

		// Verify mapped receipt disposition on the compiled strict interaction template.
		snap := h.rt.Release().Snapshot()
		route, ok := snap.Clone().Routes[routeSlug]
		if !ok || len(route.Targets) == 0 {
			t.Fatal("missing strict route")
		}
		tmpl, ok := snap.InteractionTemplate(routeSlug, route.Targets[0].ID)
		if !ok || tmpl == nil {
			t.Fatal("missing compiled strict interaction template")
		}
		doc, err := oif.ParseJSON(reqBody, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		wireReq, err := wire.NewRequest(wire.Anthropic, routeSlug, false, doc)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := tmpl.Bind(wireReq, interaction.Context{
			Headers: http.Header{
				"Anthropic-Version": {"2023-06-01"},
				"Anthropic-Beta":    {"shared-beta,caller-beta"},
			},
		})
		if err != nil {
			t.Fatalf("Bind() error = %v", err)
		}
		var sawMapped bool
		for _, d := range plan.Receipt().Dispositions {
			if d.Field == "/headers/Anthropic-Beta" && d.Disposition == "mapped" {
				sawMapped = true
			}
		}
		if !sawMapped {
			t.Fatalf("expected mapped disposition for /headers/Anthropic-Beta, got %+v", plan.Receipt().Dispositions)
		}
	})

	t.Run("transformed route merges caller and operator Anthropic-Beta before WrapDocument and strips HTTP header", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureBedrockAnthropicRoute(t, h, false, []string{"generation"}, "profile-beta,shared-beta")

		var gotHeader http.Header
		var gotBody map[string]any
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Clone()
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
			anthropicReply(w, r)
		})

		reqBody := []byte(`{"model":"` + routeSlug + `","max_tokens":16,"anthropic_beta":["body-beta"],"messages":[{"role":"user","content":"hi"}]}`)
		resp := h.do(t.Context(), http.MethodPost, "/anthropic/v1/messages", fullKey, reqBody, map[string]string{
			"Anthropic-Version": "2023-06-01",
			"Anthropic-Beta":    "shared-beta,caller-beta",
		})
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, body = %s", resp.StatusCode, data)
		}
		if got := gotHeader.Get("Anthropic-Beta"); got != "" {
			t.Fatalf("outbound HTTP request leaked Anthropic-Beta header: %q", got)
		}
		want := []any{"body-beta", "profile-beta", "shared-beta", "caller-beta"}
		gotBeta, _ := gotBody["anthropic_beta"].([]any)
		if !slices.Equal(gotBeta, want) {
			t.Fatalf("outbound anthropic_beta = %#v, want %#v", gotBody["anthropic_beta"], want)
		}
	})

	t.Run("transformed route rejects oversized Anthropic-Beta header via CheckTransformedCallerHeaders", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureBedrockAnthropicRoute(t, h, false, []string{"generation"}, strings.Repeat("p", 1025))

		reqBody := []byte(`{"model":"` + routeSlug + `","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
		resp := h.do(t.Context(), http.MethodPost, "/anthropic/v1/messages", fullKey, reqBody, map[string]string{
			"Anthropic-Version": "2023-06-01",
			"Anthropic-Beta":    strings.Repeat("c", 1025),
		})
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadRequest {
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, want 400, body = %s", resp.StatusCode, data)
		}
	})

	t.Run("transformed route rejects invalid existing anthropic_beta field", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureBedrockAnthropicRoute(t, h, false, []string{"generation"}, "profile-beta")

		reqBody := []byte(`{"model":"` + routeSlug + `","max_tokens":16,"anthropic_beta":"not-an-array","messages":[{"role":"user","content":"hi"}]}`)
		resp := h.do(t.Context(), http.MethodPost, "/anthropic/v1/messages", fullKey, reqBody, map[string]string{
			"Anthropic-Version": "2023-06-01",
			"Anthropic-Beta":    "caller-beta",
		})
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadRequest {
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, want 400, body = %s", resp.StatusCode, data)
		}
	})

	t.Run("raw bedrock_invoke passthrough leaves body untouched and never injects Anthropic-Beta header", func(t *testing.T) {
		t.Parallel()
		h := newStoredHarness(t, Config{}, SurfaceStores{ResourceStores: ResourceStores{Resources: resources.New(nil)}})
		configureBedrockAnthropicRoute(t, h, false, []string{"bedrock_invoke"}, "profile-beta")

		var gotHeader http.Header
		var gotBody []byte
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Clone()
			gotBody, _ = io.ReadAll(r.Body)
			anthropicReply(w, r)
		})

		rawPayload := `{"anthropic_version":"bedrock-2023-05-31","max_tokens":16,"messages":[{"role":"user","content":"raw"}]}`
		resp := h.do(t.Context(), http.MethodPost, "/bedrock/model/"+routeSlug+"/invoke", fullKey, []byte(rawPayload), map[string]string{
			"Anthropic-Beta": "caller-beta",
		})
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, body = %s", resp.StatusCode, data)
		}
		if got := gotHeader.Get("Anthropic-Beta"); got != "" {
			t.Fatalf("raw bedrock_invoke leaked Anthropic-Beta HTTP header: %q", got)
		}
		if string(gotBody) != rawPayload {
			t.Fatalf("raw bedrock_invoke modified payload:\ngot:  %s\nwant: %s", string(gotBody), rawPayload)
		}
	})
}
