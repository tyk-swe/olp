package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/plugin/abi"
	"github.com/tyk-swe/olp/tests/fixtures"
)

type funcPluginGuardrail struct {
	fn func(context.Context, string, abi.GuardrailRequest) (abi.GuardrailVerdict, error)
}

func (f funcPluginGuardrail) Guardrail(ctx context.Context, version string, req abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
	return f.fn(ctx, version, req)
}

func installPluginGuardrail(t testing.TB, h *harness, phase guardrail.Phase, action guardrail.Action, monitor bool, onError guardrail.OnError) {
	t.Helper()
	current := h.rt.release
	snapshot := current.Snapshot().Clone()
	route := snapshot.Routes[routeSlug]
	snapshot.Guardrails = &guardrails.Registry{
		Definitions: map[string]guardrails.Revision{
			"rev-plugin": {
				ID:            "rev-plugin",
				Revision:      1,
				GuardrailID:   "ext-guard",
				ProjectID:     "installation",
				Name:          "External Plugin",
				Type:          "plugin",
				Configuration: json.RawMessage(fmt.Sprintf(`{"plugin_id":"example","plugin_version":%q}`, strings.Repeat("a", 64))),
				TimeoutMS:     2000,
				OnError:       onError,
			},
		},
		Policies: map[string]guardrails.PolicyRevision{
			"pol-plugin": {
				ID:        "pol-plugin",
				PolicyID:  "policy",
				ProjectID: "installation",
				Entries: []guardrails.Entry{{
					GuardrailID: "ext-guard",
					RevisionID:  "rev-plugin",
					Phase:       phase,
					Action:      action,
					Monitor:     monitor,
				}},
			},
		},
		Attachments: []guardrails.Attachment{{
			ID:               "att-plugin",
			Scope:            guardrail.RouteScope,
			ScopeID:          route.ID,
			PolicyRevisionID: "pol-plugin",
		}},
	}
	credentials := map[string][]byte{}
	for _, provider := range snapshot.Providers {
		for _, slot := range provider.Slots {
			if slot.CredentialID != nil {
				credentials[*slot.CredentialID], _ = current.Credential(*slot.CredentialID)
			}
		}
	}
	installed, err := release.NewRelease(current.ID, current.Sequence+1, snapshot, credentials)
	if err != nil {
		t.Fatal(err)
	}
	h.rt.mu.Lock()
	h.rt.release = installed
	h.rt.mu.Unlock()
}

func TestStreamingExternalOutputBlockPassAndErrorInBand(t *testing.T) {
	t.Parallel()
	for _, phase := range []guardrail.Phase{guardrail.Output, guardrail.OutputStream} {
		for _, shouldBlock := range []bool{false, true} {
			name := string(phase)
			if shouldBlock {
				name += "_blocked"
			} else {
				name += "_passed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var seen string
				host := funcPluginGuardrail{fn: func(_ context.Context, _ string, req abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
					for _, s := range req.Segments {
						seen += s.Text
					}
					if shouldBlock {
						return abi.GuardrailVerdict{Action: "block", Categories: []string{"policy.bad"}}, nil
					}
					return abi.GuardrailVerdict{Action: "pass"}, nil
				}}
				h := newHarness(t, Config{}, Options{GuardrailPlugins: host})
				installPluginGuardrail(t, h, phase, guardrail.Block, false, guardrail.FailClosed)
				h.mock.set("a", streamedChat("hello ", "world"))

				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"`+routeSlug+`","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+fullKey)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				bodyBytes, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				body := string(bodyBytes)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want 200 (body: %s)", resp.StatusCode, body)
				}
				if seen != "hello world" {
					t.Fatalf("guardrail saw %q, want %q", seen, "hello world")
				}
				if shouldBlock {
					if strings.Contains(body, "data: [DONE]") {
						t.Fatalf("blocked stream must not contain [DONE]: %s", body)
					}
					if !strings.Contains(body, "guardrail_blocked") {
						t.Fatalf("blocked stream missing in-band guardrail_blocked error: %s", body)
					}
				} else {
					if !strings.Contains(body, "data: [DONE]") {
						t.Fatalf("passing stream missing [DONE]: %s", body)
					}
				}
				envs := h.sink.await(t, 1)
				if len(envs[0].GuardrailDecisions) != 1 {
					t.Fatalf("decisions = %+v", envs[0].GuardrailDecisions)
				}
				wantOutcome := guardrail.Passed
				if shouldBlock {
					wantOutcome = guardrail.Blocked
				}
				if envs[0].GuardrailDecisions[0].Outcome != wantOutcome {
					t.Fatalf("outcome = %s, want %s", envs[0].GuardrailDecisions[0].Outcome, wantOutcome)
				}
			})
		}
	}
}

func TestStreamingExternalOutputAnnotateTrailersAndTelemetry(t *testing.T) {
	t.Parallel()
	host := funcPluginGuardrail{fn: func(_ context.Context, _ string, _ abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
		return abi.GuardrailVerdict{Action: "annotate", Categories: []string{"audit.pii"}}, nil
	}}
	h := newHarness(t, Config{}, Options{GuardrailPlugins: host})
	h.rt.mu.Lock()
	auth := h.rt.keys[fullKey]
	auth.Policy.ResponseMetadata = true
	h.rt.keys[fullKey] = auth
	h.rt.mu.Unlock()
	installPluginGuardrail(t, h, guardrail.Output, guardrail.Annotate, false, guardrail.FailOpen)
	h.mock.set("a", streamedChat("alpha ", "beta"))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"`+routeSlug+`","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fullKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(bodyBytes), "data: [DONE]") {
		t.Fatalf("stream did not complete cleanly: %s", string(bodyBytes))
	}
	trailer := resp.Trailer.Get("X-OLP-Guardrails")
	if !strings.Contains(trailer, "ext-guard@rev-plugin:annotated") {
		t.Fatalf("X-OLP-Guardrails trailer = %q, want ext-guard@rev-plugin:annotated", trailer)
	}
	envs := h.sink.await(t, 1)
	if len(envs[0].GuardrailDecisions) != 1 || envs[0].GuardrailDecisions[0].Outcome != guardrail.Annotated {
		t.Fatalf("terminal envelope decisions = %+v", envs[0].GuardrailDecisions)
	}
}

func TestStreamingExternalOutputRedactStillReturns422(t *testing.T) {
	t.Parallel()
	host := funcPluginGuardrail{fn: func(_ context.Context, _ string, _ abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
		return abi.GuardrailVerdict{Action: "pass"}, nil
	}}
	h := newHarness(t, Config{}, Options{GuardrailPlugins: host})
	installPluginGuardrail(t, h, guardrail.OutputStream, guardrail.Redact, false, guardrail.FailClosed)
	h.mock.set("a", streamedChat("hello"))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"`+routeSlug+`","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fullKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (body: %s)", resp.StatusCode, string(bodyBytes))
	}
	if !strings.Contains(string(bodyBytes), "guardrail_surface_unavailable") {
		t.Fatalf("body = %s, want guardrail_surface_unavailable", string(bodyBytes))
	}
}

func TestOutputAsyncZeroLatencyAndCorrelatedEvidence(t *testing.T) {
	t.Parallel()
	for _, streaming := range []bool{false, true} {
		name := "unary"
		if streaming {
			name = "streaming"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{}, 1)
			releaseEval := make(chan struct{})
			var seenText string
			var mu sync.Mutex
			host := funcPluginGuardrail{fn: func(ctx context.Context, _ string, req abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-releaseEval:
				case <-ctx.Done():
					return abi.GuardrailVerdict{}, ctx.Err()
				}
				mu.Lock()
				for _, seg := range req.Segments {
					seenText += seg.Text
				}
				mu.Unlock()
				return abi.GuardrailVerdict{Action: "annotate", Categories: []string{"audit.async"}}, nil
			}}
			h := newHarness(t, Config{}, Options{GuardrailPlugins: host})
			installPluginGuardrail(t, h, guardrail.OutputAsync, guardrail.Annotate, false, guardrail.FailOpen)
			if streaming {
				h.mock.set("a", streamedChat("async ", "stream"))
			} else {
				h.mock.set("a", completion(modelA, "async unary"))
			}

			payload := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, routeSlug, streaming)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", "application/json")
			// Request must complete immediately even though releaseEval is still blocked.
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}

			// Wait for background worker to start, then release and drain.
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("async guardrail worker did not start")
			}
			close(releaseEval)
			if err := h.gateway.Services.DrainAsyncGuardrails(t.Context()); err != nil {
				t.Fatalf("DrainAsyncGuardrails: %v", err)
			}

			envs := h.sink.await(t, 2)
			var parent, asyncEnv events.Envelope
			for _, env := range envs {
				if env.Origin == "" || env.Origin == usage.OriginCaller {
					parent = env
				} else {
					asyncEnv = env
				}
			}
			if parent.AccountingID == "" || asyncEnv.ParentRequestID != parent.AccountingID {
				t.Fatalf("async envelope not correlated to parent AccountingID: parent=%+v async=%+v", parent, asyncEnv)
			}
			if len(asyncEnv.GuardrailDecisions) != 1 || asyncEnv.GuardrailDecisions[0].Phase != guardrail.OutputAsync || asyncEnv.GuardrailDecisions[0].Outcome != guardrail.Annotated {
				t.Fatalf("async guardrail decisions = %+v", asyncEnv.GuardrailDecisions)
			}
			mu.Lock()
			gotText := seenText
			mu.Unlock()
			wantText := "async unary"
			if streaming {
				wantText = "async stream"
			}
			if gotText != wantText {
				t.Fatalf("async guardrail saw %q, want %q", gotText, wantText)
			}
		})
	}
}

func TestAsyncGuardrailPoolSaturationAndDrain(t *testing.T) {
	t.Parallel()
	inFlight := make(chan struct{}, 2)
	releaseEval := make(chan struct{})
	host := funcPluginGuardrail{fn: func(ctx context.Context, _ string, _ abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
		inFlight <- struct{}{}
		select {
		case <-releaseEval:
			return abi.GuardrailVerdict{Action: "pass"}, nil
		case <-ctx.Done():
			return abi.GuardrailVerdict{}, ctx.Err()
		}
	}}
	h, wait := harnessWithCompletion(t, Config{MaxAsyncGuardrailInFlight: 1}, Options{GuardrailPlugins: host})
	installPluginGuardrail(t, h, guardrail.OutputAsync, guardrail.Annotate, false, guardrail.FailOpen)

	// First request occupies the single async slot.
	resp, _ := h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"one"}]`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d", resp.StatusCode)
	}
	wait()
	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("first async job did not start")
	}

	// Second request should be dropped because the pool capacity (1) is saturated.
	resp, _ = h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"two"}]`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second status = %d", resp.StatusCode)
	}
	wait()
	evaluated, dropped := h.gateway.Services.AsyncGuardrailCounts()
	if evaluated != 1 || dropped != 1 {
		t.Fatalf("AsyncGuardrailCounts() = (%d, %d), want (1, 1)", evaluated, dropped)
	}

	// DrainAsyncGuardrails waits for the in-flight job to complete cleanly.
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- h.gateway.Services.DrainAsyncGuardrails(t.Context())
	}()
	close(releaseEval)
	if err := <-drainDone; err != nil {
		t.Fatalf("DrainAsyncGuardrails: %v", err)
	}

	// After drain closes intake, further requests increment dropped.
	resp, _ = h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"three"}]`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("third status = %d", resp.StatusCode)
	}
	wait()
	evaluated, dropped = h.gateway.Services.AsyncGuardrailCounts()
	if evaluated != 1 || dropped != 2 {
		t.Fatalf("after drain AsyncGuardrailCounts() = (%d, %d), want (1, 2)", evaluated, dropped)
	}
}

func TestGuardrailSurfaceGateSkipsOutputAsync(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	installPluginGuardrail(t, h, guardrail.OutputAsync, guardrail.Annotate, false, guardrail.FailOpen)

	req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
	rec := httptest.NewRecorder()
	run := newRun(h.gateway.Entry.begin(rec, req), wire.File, Principal{actor: "api_key", keyID: h.keyID}, lineage{}, initialPlan{operation: "files"})
	route := h.rt.Release().Snapshot().Route(routeSlug)
	if err := run.GuardrailSurfaceGate(&route); err != nil {
		t.Fatalf("GuardrailSurfaceGate returned error for output_async policy: %v", err)
	}
	decisions := run.Accounting.guard.Evidence()
	if len(decisions) != 1 || decisions[0].Phase != guardrail.OutputAsync || decisions[0].Outcome != guardrail.Skipped {
		t.Fatalf("GuardrailSurfaceGate decisions = %+v, want 1 Skipped output_async", decisions)
	}
}

func TestStreamingPostStreamAnnotateFailClosedAcrossWireFormats(t *testing.T) {
	t.Parallel()
	protocols := []struct {
		name, kind, profile, surface, path, body, stream string
		headers                                          map[string]string
		wantTrailer                                      string
	}{
		{
			name:        "chat",
			kind:        "openai",
			profile:     "openai-chat",
			surface:     "openai",
			path:        "/v1/chat/completions",
			body:        `{"model":"` + routeSlug + `","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			stream:      "openai-chat",
			wantTrailer: "data: [DONE]",
		},
		{
			name:        "completions",
			kind:        "openai",
			profile:     "openai-completions",
			surface:     "openai",
			path:        "/v1/completions",
			body:        `{"model":"` + routeSlug + `","stream":true,"prompt":"hi"}`,
			stream:      "completions",
			wantTrailer: "data: [DONE]",
		},
		{
			name:        "responses",
			kind:        "openai",
			profile:     "openai-responses",
			surface:     "openai",
			path:        "/v1/responses",
			body:        `{"model":"` + routeSlug + `","stream":true,"input":"hi","store":false}`,
			stream:      "responses",
			wantTrailer: `"response.completed"`,
		},
		{
			name:        "anthropic",
			kind:        "anthropic",
			profile:     "anthropic-messages",
			surface:     "anthropic",
			path:        "/anthropic/v1/messages",
			body:        `{"model":"` + routeSlug + `","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
			stream:      "anthropic-messages",
			headers:     map[string]string{"Anthropic-Version": "2023-06-01"},
			wantTrailer: "message_stop",
		},
		{
			name:        "gemini",
			kind:        "gemini",
			profile:     "gemini-generation",
			surface:     "gemini",
			path:        "/gemini/v1beta/models/" + routeSlug + ":streamGenerateContent?alt=sse",
			body:        `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			stream:      "gemini-generate-content",
			wantTrailer: `"finishReason"`,
		},
		{
			name:    "bedrock",
			kind:    "bedrock",
			profile: "bedrock-converse",
			surface: "bedrock",
			path:    "/bedrock/model/" + routeSlug + "/converse-stream",
			body:    `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16}}`,
			stream:  "bedrock",
		},
	}

	for _, tc := range protocols {
		for _, mode := range []string{"error", "timeout"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				host := funcPluginGuardrail{fn: func(ctx context.Context, _ string, _ abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
					if mode == "timeout" {
						<-ctx.Done()
						return abi.GuardrailVerdict{}, ctx.Err()
					}
					return abi.GuardrailVerdict{}, errors.New("evaluator unavailable")
				}}
				h := strictRelease(t, newHarness(t, Config{}, Options{GuardrailPlugins: host}), func(snapshot *routing.Snapshot) {
					for id, provider := range snapshot.Providers {
						provider.Kind, provider.ProfileID = connectors.Kind(tc.kind), tc.profile
						provider.ProfileRevision = connectors.ProfileRevision
						provider.VendorID = ""
						if tc.profile == "openai-completions" {
							provider.VendorID = "openai"
						}
						if tc.kind == "bedrock" {
							provider.CloudRegion = "us-east-1"
							provider.AuthMode = "static"
						}
						provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: tc.surface, Mode: "streaming"}}
						snapshot.Providers[id] = provider
					}
				})
				h.rt.mu.Lock()
				auth := h.rt.keys[fullKey]
				auth.Policy.ResponseMetadata = true
				h.rt.keys[fullKey] = auth
				h.rt.mu.Unlock()
				installPluginGuardrail(t, h, guardrail.Output, guardrail.Annotate, false, guardrail.FailClosed)
				if mode == "timeout" {
					current := h.rt.release
					snap := current.Snapshot().Clone()
					def := snap.Guardrails.Definitions["rev-plugin"]
					def.TimeoutMS = 20
					snap.Guardrails.Definitions["rev-plugin"] = def
					creds := map[string][]byte{}
					for _, provider := range snap.Providers {
						for _, slot := range provider.Slots {
							if slot.CredentialID != nil {
								creds[*slot.CredentialID], _ = current.Credential(*slot.CredentialID)
							}
						}
					}
					installed, err := release.NewRelease(current.ID, current.Sequence+1, snap, creds)
					if err != nil {
						t.Fatal(err)
					}
					h.rt.mu.Lock()
					h.rt.release = installed
					h.rt.mu.Unlock()
				}
				if tc.kind == "bedrock" {
					serveBedrock(t, h)
				}

				contentType := "text/event-stream"
				var reply []byte
				switch tc.stream {
				case "bedrock":
					contentType = "application/vnd.amazon.eventstream"
					reply = cacheBedrockStream(t)
				case "completions":
					reply = []byte("data: {\"id\":\"cmpl-1\",\"object\":\"text_completion\",\"choices\":[{\"index\":0,\"text\":\"hello\"}]}\n\ndata: [DONE]\n\n")
				case "responses":
					for _, event := range streamedEvents("hello") {
						reply = append(reply, []byte("data: "+event+"\n\n")...)
					}
				default:
					var err error
					reply, err = fixtures.Files.ReadFile("streams/" + tc.stream + ".sse")
					if err != nil {
						t.Fatal(err)
					}
				}
				h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", contentType)
					_, _ = w.Write(reply)
				})

				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+tc.path, strings.NewReader(tc.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+fullKey)
				req.Header.Set("Content-Type", "application/json")
				for k, v := range tc.headers {
					req.Header.Set(k, v)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				bodyBytes, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want 200 (body: %s)", resp.StatusCode, string(bodyBytes))
				}

				if tc.stream == "bedrock" {
					dec := eventstream.NewDecoder()
					r := bytes.NewReader(bodyBytes)
					sawStop := false
					for r.Len() > 0 {
						msg, decErr := dec.Decode(r, nil)
						if decErr != nil {
							t.Fatalf("decode bedrock stream: %v", decErr)
						}
						if mt := msg.Headers.Get(":message-type"); mt != nil && mt.String() == "exception" {
							t.Fatalf("unexpected bedrock exception frame after annotate failure: %+v %s", msg.Headers, string(msg.Payload))
						}
						if et := msg.Headers.Get(":event-type"); et != nil && et.String() == "messageStop" {
							sawStop = true
						}
					}
					if !sawStop {
						t.Fatal("bedrock stream missing messageStop")
					}
				} else {
					body := string(bodyBytes)
					if !strings.Contains(body, tc.wantTrailer) {
						t.Fatalf("stream missing completion marker %q: %s", tc.wantTrailer, body)
					}
					if strings.Contains(body, "guardrail_blocked") || strings.Contains(body, "event: error") {
						t.Fatalf("stream emitted synthetic error frame after completion marker: %s", body)
					}
				}

				trailer := resp.Trailer.Get("X-OLP-Guardrails")
				if !strings.Contains(trailer, "ext-guard@rev-plugin:failed_open") {
					t.Fatalf("X-OLP-Guardrails trailer = %q, want ext-guard@rev-plugin:failed_open", trailer)
				}
				envs := h.sink.await(t, 1)
				if len(envs[0].GuardrailDecisions) != 1 || envs[0].GuardrailDecisions[0].Outcome != guardrail.FailedOpen {
					t.Fatalf("terminal envelope decisions = %+v, want 1 failed_open", envs[0].GuardrailDecisions)
				}
			})
		}
	}
}
