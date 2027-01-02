package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestToolLookupFailureMapping(t *testing.T) {
	cases := []struct {
		found toolLookup
		want  *apiError
	}{
		{toolFound, nil},
		{toolDrifted, errToolDefinitionChanged},
		{toolInvalidSchema, errToolSchemaInvalid},
		{toolServerMissing, errToolNotFound},
		{toolMissing, errToolNotFound},
	}
	for _, tc := range cases {
		if got := toolLookupFailure(tc.found); got != tc.want {
			t.Errorf("toolLookupFailure(%v) = %v, want %v", tc.found, got, tc.want)
		}
	}
}

func TestCompletedToolStatus(t *testing.T) {
	if got := completedToolStatus(upstream.ToolResult{}); got != accounting.StatusSucceeded {
		t.Errorf("successful result status = %q, want %q", got, accounting.StatusSucceeded)
	}
	if got := completedToolStatus(upstream.ToolResult{IsError: true}); got != accounting.StatusUpstreamError {
		t.Errorf("error result status = %q, want %q", got, accounting.StatusUpstreamError)
	}
}

func TestRepeatOutcomePrecedence(t *testing.T) {
	cases := []struct {
		repeat    *accounting.RetainedCall
		hasResult bool
		want      repeatKind
	}{
		{&accounting.RetainedCall{Conflict: true, Status: accounting.StatusSucceeded}, true, repeatConflict},
		{&accounting.RetainedCall{Status: accounting.StatusGuardrailBlocked}, true, repeatGuardrailBlocked},
		{&accounting.RetainedCall{Status: accounting.StatusInProgress}, true, repeatInProgress},
		{&accounting.RetainedCall{Status: accounting.StatusOutcomeUnknown}, true, repeatOutcomeUnknown},
		{&accounting.RetainedCall{Status: accounting.StatusSucceeded}, true, repeatRetainedResult},
		{&accounting.RetainedCall{Status: accounting.StatusSucceeded}, false, repeatResultNotRetained},
	}
	for _, tc := range cases {
		if got := repeatOutcome(tc.repeat, tc.hasResult); got != tc.want {
			t.Errorf("repeatOutcome(%+v, %v) = %v, want %v", tc.repeat, tc.hasResult, got, tc.want)
		}
	}
}

func TestRepeatFailureCodesAreStablePerKind(t *testing.T) {
	seen := map[string]repeatKind{}
	for _, kind := range []repeatKind{repeatConflict, repeatInProgress, repeatOutcomeUnknown, repeatResultNotRetained} {
		code, message := repeatFailure(kind)
		if code == "" || message == "" {
			t.Fatalf("repeatFailure(%v) returned empty code or message", kind)
		}
		if other, dup := seen[code]; dup {
			t.Fatalf("repeatFailure code %q shared by kinds %v and %v", code, other, kind)
		}
		seen[code] = kind
	}
	fallback, _ := repeatFailure(repeatRetainedResult)
	notRetained, _ := repeatFailure(repeatResultNotRetained)
	if fallback == "" || fallback != notRetained {
		t.Fatalf("repeatFailure fallback code %q, want the not-retained code %q", fallback, notRetained)
	}
}

func TestValidCallIDBounds(t *testing.T) {
	if !validCallID("call-1") {
		t.Error("validCallID rejected an ordinary identifier")
	}
	if !validCallID(strings.Repeat("a", maxCallIDBytes)) {
		t.Error("validCallID rejected an identifier at the byte bound")
	}
	for _, raw := range []string{"", "   ", strings.Repeat("a", maxCallIDBytes+1), "call\x01", "call\x7f"} {
		if validCallID(raw) {
			t.Errorf("validCallID accepted %q", raw)
		}
	}
}

func TestNegotiateProtocolFallsBackToPreferred(t *testing.T) {
	supported := messages.SupportedProtocols()
	if len(supported) == 0 {
		t.Fatal("no supported protocols reported")
	}
	for _, version := range supported {
		if got := messages.NegotiateProtocol(version); got != version {
			t.Errorf("messages.NegotiateProtocol(%q) = %q, want the requested version", version, got)
		}
	}
	if got := messages.NegotiateProtocol("1900-01-01"); got != supported[0] {
		t.Errorf("messages.NegotiateProtocol(unsupported) = %q, want preferred %q", got, supported[0])
	}
}

func TestExecuteSettlementAndReplay(t *testing.T) {
	decisions := []guardrail.Evidence{{Phase: guardrail.Output, Outcome: "evaluated"}}
	for _, tc := range []struct {
		name    string
		isError bool
		refusal error
		status  accounting.Status
	}{
		{name: "success", status: accounting.StatusSucceeded},
		{name: "upstream error", isError: true, status: accounting.StatusUpstreamError},
		{name: "guardrail refusal", refusal: guardrails.ErrBlocked, status: accounting.StatusGuardrailBlocked},
	} {
		for _, settlementFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/settlement_failed=%t", tc.name, settlementFails), func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				fixture := newExecutionFixture(t, executionScenario{isError: tc.isError, settlementFails: settlementFails, cancel: cancel,
					guard: func(_ context.Context, evaluation GuardrailEvaluation) (guardrails.Result, error) {
						if evaluation.Phase == guardrail.Input {
							return guardrails.Result{Segments: evaluation.Segments}, nil
						}
						if evaluation.Phase != guardrail.Output || evaluation.RequestID != "attempt" {
							t.Fatalf("unexpected guardrail evaluation: %+v", evaluation)
						}
						return guardrails.Result{Changed: true, Segments: slices.Collect(func(yield func(guardrails.Segment) bool) {
							for _, segment := range evaluation.Segments {
								if segment.ID == "content0" {
									if !yield(guardrails.Segment{ID: segment.ID, Text: "redacted"}) {
										return
									}
									continue
								}
								if !yield(segment) {
									return
								}
							}
						}), Decisions: decisions}, tc.refusal
					},
				})
				execution := fixture.executor.Execute(ctx, fixture.request)
				if len(fixture.ledger.settled) != 1 || len(fixture.peer.calls) != 1 || len(fixture.ledger.dispatched) != 1 {
					t.Fatalf("call was not dispatched and settled exactly once: %+v", execution)
				}
				evidence := <-fixture.ledger.settled
				dispatched := <-fixture.ledger.dispatched
				expectedText := func() string {
					if tc.refusal != nil {
						return "original"
					}
					return "redacted"
				}()
				expected := upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: expectedText}}, StructuredContent: json.RawMessage(`{"value":42}`), IsError: tc.isError}
				encoded, err := json.Marshal(expected)
				if err != nil {
					t.Fatal(err)
				}
				if evidence.Status != tc.status || evidence.ResultDigest != digestBytes(encoded) || evidence.IsError != tc.isError || evidence.ServerID != fixture.request.Tool.ServerID || evidence.ServerRevisionID != fixture.request.Tool.ServerRevisionID || !evidence.StartedAt.Equal(dispatched.StartedAt) || evidence.CompletedAt.Before(evidence.StartedAt) || !reflect.DeepEqual(evidence.GuardrailDecisions, decisions) {
					t.Fatalf("incorrect settlement evidence: %+v", evidence)
				}
				if !execution.ListChanged || execution.Certification != sessions.Certified {
					t.Fatalf("lost certification metadata: %+v", execution)
				}
				if settlementFails {
					uncertain, ok := execution.Outcome.(Uncertain)
					if !ok || uncertain.Message == "" || len(fixture.ledger.unknown) != 1 {
						t.Fatalf("failed settlement exposed a result: %+v", execution)
					}
					unknown := <-fixture.ledger.unknown
					if unknown.Status != accounting.StatusOutcomeUnknown || unknown.ResultDigest != evidence.ResultDigest || unknown.IsError != evidence.IsError || !reflect.DeepEqual(unknown.GuardrailDecisions, evidence.GuardrailDecisions) || !reflect.DeepEqual(unknown.IdentityDecisions, evidence.IdentityDecisions) {
						t.Fatalf("uncertain outcome lost evidence: %+v", unknown)
					}
				} else if tc.refusal != nil {
					blocked, ok := execution.Outcome.(Blocked)
					if !ok || blocked.Failure.Code != "guardrail_blocked" {
						t.Fatalf("guardrail refusal exposed a result: %+v", execution)
					}
				} else {
					completed, ok := execution.Outcome.(Completed)
					if !ok || !reflect.DeepEqual(completed.Result, expected) {
						t.Fatalf("wrong completed result: %+v", execution)
					}
					completed.Result.Content[0].Text = "caller modified result"
					completed.Result.StructuredContent[0] = '['
				}
				repeated := fixture.executor.Execute(t.Context(), fixture.request)
				if len(fixture.peer.calls) != 1 {
					t.Fatal("replay dispatched the tool again")
				}
				if settlementFails || tc.refusal != nil {
					if _, ok := repeated.Outcome.(ReplayUnavailable); !ok {
						t.Fatalf("replay exposed an unavailable result: %+v", repeated)
					}
					return
				}
				replayed, ok := repeated.Outcome.(Replayed)
				if !ok || !reflect.DeepEqual(replayed.Result, expected) {
					t.Fatalf("replay lost or shared the retained result: %+v", repeated)
				}
			})
		}
	}
}

func TestExecuteRefusesBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		scenario   executionScenario
	}{
		{name: "catalog drift", code: "tool_definition_changed", scenario: executionScenario{drift: true}},
		{name: "authorization revoked", code: "permission_denied", scenario: executionScenario{denySecondCheck: true}},
		{name: "personal grant revoked", code: "user_grant_required", scenario: executionScenario{revokedGrant: true}},
		{name: "dispatch record failed", code: "debit_ledger_unavailable", scenario: executionScenario{dispatchFails: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newExecutionFixture(t, tc.scenario)
			result := fixture.executor.Execute(t.Context(), fixture.request)
			refused, ok := result.Outcome.(Refused)
			if !ok || refused.Failure.Code != tc.code || len(fixture.peer.calls) != 0 || len(fixture.ledger.released) != 1 {
				t.Fatalf("call crossed the dispatch boundary: %+v", result)
			}
		})
	}
}

func TestExecuteTransportFailureIsNeverRetried(t *testing.T) {
	fixture := newExecutionFixture(t, executionScenario{callFails: true})
	first := fixture.executor.Execute(t.Context(), fixture.request)
	if _, ok := first.Outcome.(Uncertain); !ok {
		t.Fatalf("transport failure was not uncertain: %+v", first)
	}
	repeated := fixture.executor.Execute(t.Context(), fixture.request)
	unavailable, ok := repeated.Outcome.(ReplayUnavailable)
	if !ok || unavailable.Call.Status != accounting.StatusOutcomeUnknown || len(fixture.peer.calls) != 1 || len(fixture.ledger.settled) != 0 || len(fixture.ledger.released) != 0 {
		t.Fatalf("uncertain dispatch was retried, released or settled: %+v", repeated)
	}
}

func TestExecuteUpstreamRPCErrorSettlesAsUpstreamError(t *testing.T) {
	rpcErr := &upstream.RPCError{Code: -32602, Message: "invalid query", Data: json.RawMessage(`{"field":"query"}`)}
	encoded, err := json.Marshal(rpcErr)
	if err != nil {
		t.Fatal(err)
	}
	wantDigest := digestBytes(encoded)

	for _, settlementFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("settlement_failed=%t", settlementFails), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fixture := newExecutionFixture(t, executionScenario{
				rpcErr:          rpcErr,
				settlementFails: settlementFails,
				cancel:          cancel,
			})
			execution := fixture.executor.Execute(ctx, fixture.request)
			if len(fixture.ledger.settled) != 1 || len(fixture.peer.calls) != 1 || len(fixture.ledger.dispatched) != 1 {
				t.Fatalf("RPC error call was not dispatched and settled once: %+v", execution)
			}
			evidence := <-fixture.ledger.settled
			if evidence.Status != accounting.StatusUpstreamError || !evidence.IsError || evidence.ResultDigest != wantDigest {
				t.Fatalf("unexpected settlement evidence: %+v", evidence)
			}
			if !execution.ListChanged || execution.Certification != sessions.Certified {
				t.Fatalf("lost certification metadata: %+v", execution)
			}
			if settlementFails {
				uncertain, ok := execution.Outcome.(Uncertain)
				if !ok || uncertain.Message == "" || len(fixture.ledger.unknown) != 1 {
					t.Fatalf("failed settlement did not fall back to Uncertain: %+v", execution)
				}
				unknown := <-fixture.ledger.unknown
				if unknown.Status != accounting.StatusOutcomeUnknown || !unknown.IsError || unknown.ResultDigest != wantDigest {
					t.Fatalf("unexpected fallback unknown evidence: %+v", unknown)
				}
			} else {
				failed, ok := execution.Outcome.(UpstreamFailed)
				if !ok || failed.Receipt.AttemptID != "attempt" || failed.Receipt.DispatchID != "dispatch" || !reflect.DeepEqual(failed.Error, rpcErr) {
					t.Fatalf("unexpected UpstreamFailed outcome: %+v", execution)
				}
				if len(fixture.ledger.unknown) != 0 {
					t.Fatalf("settled RPC error should not call MarkUnknown")
				}
			}
			repeated := fixture.executor.Execute(t.Context(), fixture.request)
			if len(fixture.peer.calls) != 1 {
				t.Fatal("replay re-dispatched RPC error call")
			}
			unavailable, ok := repeated.Outcome.(ReplayUnavailable)
			if !ok {
				t.Fatalf("expected ReplayUnavailable on repeat, got %+v", repeated)
			}
			if !settlementFails && unavailable.Call.Status != accounting.StatusUpstreamError {
				t.Fatalf("repeat status = %q, want %q", unavailable.Call.Status, accounting.StatusUpstreamError)
			}
		})
	}
}

func TestExecuteSuppressesSensitiveRPCDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, message, data string
		guarded             bool
	}{
		{"message", "Bearer credential", "null", false},
		{"nested data", "invalid query", `{"details":[{"token":"cred\u0065ntial"}]}`, false},
		{"output guardrails", "original", `{"query":"original"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scenario := executionScenario{rpcErr: &upstream.RPCError{Code: -32602, Message: tc.message, Data: json.RawMessage(tc.data)}}
			if tc.guarded {
				scenario.guard = func(_ context.Context, eval GuardrailEvaluation) (guardrails.Result, error) {
					return guardrails.Result{Segments: eval.Segments}, nil
				}
			}
			fixture := newExecutionFixture(t, scenario)
			fixture.request.Tool.OAuth = &routing.MCPOAuth{}
			execution := fixture.executor.Execute(t.Context(), fixture.request)
			failure, ok := execution.Outcome.(UpstreamFailed)
			if !ok || failure.Error == nil || failure.Error.Code != -32602 || failure.Error.Message == tc.message || len(failure.Error.Data) != 0 {
				t.Fatal("expected upstream code with sensitive diagnostics suppressed")
			}
		})
	}
}

func TestExecuteWithholdsResultReflectingCredential(t *testing.T) {
	for name, result := range map[string]upstream.ToolResult{
		"text":       {Content: []upstream.ToolContent{{Type: "text", Text: "Bearer credential"}}},
		"structured": {Content: []upstream.ToolContent{}, StructuredContent: json.RawMessage(`{"token":"cred\u0065ntial"}`)},
		"image":      {Content: []upstream.ToolContent{{Type: "image", Data: base64.StdEncoding.EncodeToString([]byte("credential")), MimeType: "image/png"}}},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newExecutionFixture(t, executionScenario{result: &result})
			fixture.request.Tool.OAuth = &routing.MCPOAuth{}
			execution := fixture.executor.Execute(t.Context(), fixture.request)
			if _, ok := execution.Outcome.(UpstreamFailed); !ok {
				t.Fatalf("reflected credential reached the caller: %+v", execution.Outcome)
			}
			if evidence := <-fixture.ledger.settled; evidence.Status != accounting.StatusUpstreamError {
				t.Fatalf("settled status = %q, want %q", evidence.Status, accounting.StatusUpstreamError)
			}
			repeated := fixture.executor.Execute(t.Context(), fixture.request)
			if _, ok := repeated.Outcome.(ReplayUnavailable); !ok {
				t.Fatalf("replay exposed the withheld result: %+v", repeated.Outcome)
			}
		})
	}
}

func TestCloneToolResultDeepClonesResourceBlocks(t *testing.T) {
	text := "original"
	size := int64(42)
	original := upstream.ToolResult{
		Content: []upstream.ToolContent{
			{
				Type: "resource",
				Resource: &upstream.ResourceContents{
					URI:      "file:///a.txt",
					MimeType: "text/plain",
					Text:     &text,
					Meta:     json.RawMessage(`{"k":"v"}`),
				},
				Annotations: json.RawMessage(`{"priority":1}`),
				Meta:        json.RawMessage(`{"m":1}`),
			},
			{
				Type:  "resource_link",
				URI:   "https://example.com/a",
				Name:  "a",
				Size:  &size,
				Icons: []upstream.ResourceIcon{{Src: "https://example.com/i.png", Sizes: []string{"48x48"}}},
			},
		},
		StructuredContent: json.RawMessage(`{"ok":true}`),
		Meta:              json.RawMessage(`{"trace":"top"}`),
	}
	cloned := cloneToolResult(original)
	*cloned.Content[0].Resource.Text = "mutated"
	cloned.Content[0].Resource.Meta[0] = '['
	cloned.Content[0].Annotations[0] = '['
	cloned.Content[0].Meta[0] = '['
	*cloned.Content[1].Size = 99
	cloned.Content[1].Icons[0].Sizes[0] = "96x96"
	cloned.StructuredContent[0] = '['
	cloned.Meta[0] = '['

	if *original.Content[0].Resource.Text != "original" ||
		string(original.Content[0].Resource.Meta) != `{"k":"v"}` ||
		string(original.Content[0].Annotations) != `{"priority":1}` ||
		string(original.Content[0].Meta) != `{"m":1}` ||
		*original.Content[1].Size != 42 ||
		original.Content[1].Icons[0].Sizes[0] != "48x48" ||
		string(original.StructuredContent) != `{"ok":true}` ||
		string(original.Meta) != `{"trace":"top"}` {
		t.Fatalf("mutating clone aliased original: %+v", original)
	}
}

func TestExecuteGuardrailRewriteAndReplayPreserveMetadata(t *testing.T) {
	for _, tc := range []struct {
		name       string
		structured json.RawMessage
	}{
		{name: "without_structured_content"},
		{name: "with_structured_content", structured: json.RawMessage(`{"value":42}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstreamResult := upstream.ToolResult{
				Content: []upstream.ToolContent{
					{
						Type:        "text",
						Text:        "original secret",
						Annotations: json.RawMessage(`{"audience":["user"],"priority":0.5}`),
						Meta:        json.RawMessage(`{"source":"upstream"}`),
					},
				},
				StructuredContent: tc.structured,
				Meta:              json.RawMessage(`{"trace":"top-1"}`),
			}
			fixture := newExecutionFixture(t, executionScenario{
				result: &upstreamResult,
				guard: func(_ context.Context, evaluation GuardrailEvaluation) (guardrails.Result, error) {
					if evaluation.Phase == guardrail.Input {
						return guardrails.Result{Segments: evaluation.Segments}, nil
					}
					return guardrails.Result{
						Changed: true,
						Segments: slices.Collect(func(yield func(guardrails.Segment) bool) {
							for _, segment := range evaluation.Segments {
								if segment.ID == "content0" {
									if !yield(guardrails.Segment{ID: segment.ID, Text: "redacted"}) {
										return
									}
									continue
								}
								if !yield(segment) {
									return
								}
							}
						}),
					}, nil
				},
			})

			execution := fixture.executor.Execute(t.Context(), fixture.request)
			completed, ok := execution.Outcome.(Completed)
			if !ok {
				t.Fatalf("expected Completed outcome, got %+v", execution)
			}
			want := upstream.ToolResult{
				Content: []upstream.ToolContent{
					{
						Type:        "text",
						Text:        "redacted",
						Annotations: json.RawMessage(`{"audience":["user"],"priority":0.5}`),
						Meta:        json.RawMessage(`{"source":"upstream"}`),
					},
				},
				StructuredContent: tc.structured,
				Meta:              json.RawMessage(`{"trace":"top-1"}`),
			}
			if !reflect.DeepEqual(completed.Result, want) {
				t.Fatalf("completed result = %+v, want %+v", completed.Result, want)
			}

			// Mutate returned slices to verify replay cache holds an isolated deep clone.
			completed.Result.Content[0].Annotations[0] = '['
			completed.Result.Content[0].Meta[0] = '['
			completed.Result.Meta[0] = '['

			repeated := fixture.executor.Execute(t.Context(), fixture.request)
			replayed, ok := repeated.Outcome.(Replayed)
			if !ok {
				t.Fatalf("expected Replayed outcome, got %+v", repeated)
			}
			if !reflect.DeepEqual(replayed.Result, want) {
				t.Fatalf("replayed result = %+v, want %+v", replayed.Result, want)
			}
		})
	}
}

func TestProjectToolResultTreatsResourceBlocksAsOpaque(t *testing.T) {
	text := "hello"
	for _, block := range []upstream.ToolContent{
		{Type: "resource", Resource: &upstream.ResourceContents{URI: "file:///a.txt", Text: &text}},
		{Type: "resource_link", URI: "https://example.com/a", Name: "a"},
	} {
		surface, err := projectToolResult(CallRequest{Tool: routing.MCPToolsetTool{Alias: "lookup"}}, upstream.ToolResult{Content: []upstream.ToolContent{block}})
		if err != nil {
			t.Fatalf("projectToolResult(%s): %v", block.Type, err)
		}
		if !surface.opaque || len(surface.segments) != 0 {
			t.Fatalf("projectToolResult(%s) = opaque:%t segments:%d, want opaque:true segments:0", block.Type, surface.opaque, len(surface.segments))
		}
	}
}

type executionScenario struct {
	isError, settlementFails, drift, denySecondCheck, revokedGrant, dispatchFails, callFails bool
	rpcErr                                                                                   *upstream.RPCError
	result                                                                                   *upstream.ToolResult
	cancel                                                                                   context.CancelFunc
	guard                                                                                    func(context.Context, GuardrailEvaluation) (guardrails.Result, error)
}
type executionFixture struct {
	executor *Executor
	request  CallRequest
	ledger   *executionLedger
	peer     *executionPeer
}

func newExecutionFixture(t *testing.T, scenario executionScenario) executionFixture {
	t.Helper()
	project := "project"
	ledger := &executionLedger{t: t, reservation: &accounting.Reservation{AttemptID: "attempt", DispatchID: "dispatch"}, scenario: scenario,
		settled: make(chan accounting.AttemptEvidence, 2), unknown: make(chan accounting.AttemptEvidence, 2), dispatched: make(chan accounting.AttemptEvidence, 2), released: make(chan struct{}, 2)}
	peer := &executionPeer{t: t, ledger: ledger, scenario: scenario, calls: make(chan json.RawMessage, 2)}
	catalog, err := upstream.CertifyCatalog(t.Context(), peer, nil)
	if err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		if scenario.drift {
			return "changed"
		}
		return catalog.Digest
	}()
	policy := func() ToolPolicies {
		if scenario.guard == nil {
			return nil
		}
		engine, err := guardrails.Compile([]guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: guardrail.Output, Action: guardrail.Redact}}, map[string]guardrails.Revision{
			"revision": {ID: "revision", GuardrailID: "guard", Type: "builtin.keywords", Configuration: json.RawMessage(`{"words":["original"]}`), TimeoutMS: 1000, OnError: guardrail.FailClosed},
		})
		if err != nil {
			t.Fatal(err)
		}
		return executionPolicies{engine: engine}
	}()
	executor := NewExecutor(ExecutorOptions{Log: slog.New(slog.DiscardHandler), Authority: executionAuthority{denySecond: scenario.denySecondCheck, checks: make(chan struct{}, 4)},
		Grants: executionGrants{revoked: scenario.revokedGrant}, Connect: func(context.Context, string, []byte, upstream.TransportOptions) (upstream.Upstream, error) {
			return peer, nil
		},
		Ledger: ledger, Limiter: executionLimiter{}, Auth: secrets.NewAuthKey(make([]byte, 32), "installation"), Guardrails: scenario.guard,
	})
	return executionFixture{executor: executor, ledger: ledger, peer: peer, request: CallRequest{Authority: authority.Authority{ID: "principal", ProjectID: &project},
		ToolsetID: "toolset", ToolsetRevisionID: "toolset-revision", CallID: "call", Arguments: json.RawMessage(`{}`), Policies: policy,
		Tool: routing.MCPToolsetTool{ServerID: "server", ServerRevisionID: "revision", Name: "lookup", Alias: "lookup", CatalogDigest: digest, OAuth: func() *routing.MCPOAuth {
			if scenario.revokedGrant {
				return &routing.MCPOAuth{}
			}
			return nil
		}()},
	}}
}

type executionPolicies struct{ engine *guardrails.Engine }

func (p executionPolicies) ToolGuardrailEngine(string, string) *guardrails.Engine { return p.engine }

type executionLimiter struct{ record func(admission.Request) }

func (l executionLimiter) Reserve(_ context.Context, req admission.Request) (*admission.Lease, error) {
	if l.record != nil {
		l.record(req)
	}
	return nil, nil
}

func (l executionLimiter) ReserveAll(_ context.Context, reqs []admission.Request) ([]*admission.Lease, int, error) {
	for _, req := range reqs {
		if l.record != nil {
			l.record(req)
		}
	}
	return nil, -1, nil
}

type executionAuthority struct {
	denySecond bool
	checks     chan struct{}
}

func (a executionAuthority) AuthorizeMCPTool(authority.Authority, string, string, string, string, string) error {
	a.checks <- struct{}{}
	if a.denySecond && len(a.checks) == 2 {
		return errors.New("authority revoked")
	}
	return nil
}
func (executionAuthority) AdmitTaskCapabilityAttempt(context.Context, authority.Authority, string, string, string, *string, string) error {
	return nil
}
func (executionAuthority) VerifyEntraUser(context.Context, string, authority.Authority, string, string) (workload.UserAssertion, error) {
	return workload.UserAssertion{}, errors.New("not configured")
}

type executionGrants struct{ revoked bool }

func (executionGrants) Resolve(context.Context, authority.Authority, routing.MCPToolsetTool) ([]byte, error) {
	return []byte("credential"), nil
}
func (executionGrants) ResolveEntra(context.Context, authority.Authority, routing.MCPToolsetTool, workload.UserAssertion) ([]byte, error) {
	return nil, errors.New("not configured")
}
func (executionGrants) Delegate(context.Context, authority.Authority, routing.MCPToolsetTool) ([]byte, error) {
	return nil, errors.New("not configured")
}
func (g executionGrants) CheckGrant(context.Context, authority.Authority, routing.MCPToolsetTool) error {
	if g.revoked {
		return errors.New("grant revoked")
	}
	return nil
}

type executionPeer struct {
	t        *testing.T
	ledger   *executionLedger
	scenario executionScenario
	calls    chan json.RawMessage
}

func (p *executionPeer) Protocol() string { return messages.SupportedProtocols()[0] }
func (p *executionPeer) Capabilities() upstream.Capabilities {
	return upstream.Capabilities{Tools: true}
}
func (p *executionPeer) ListTools(context.Context, string) (upstream.ToolList, error) {
	return upstream.ToolList{Tools: []upstream.ListedTool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}}}, nil
}
func (p *executionPeer) ListResources(context.Context, string) (upstream.ResourceList, error) {
	return upstream.ResourceList{}, upstream.ErrTransport
}
func (p *executionPeer) ListResourceTemplates(context.Context, string) (upstream.ResourceTemplateList, error) {
	return upstream.ResourceTemplateList{}, upstream.ErrTransport
}
func (p *executionPeer) ReadResource(context.Context, string) (upstream.ReadResourceResult, error) {
	return upstream.ReadResourceResult{}, upstream.ErrTransport
}
func (p *executionPeer) ListPrompts(context.Context, string) (upstream.PromptList, error) {
	return upstream.PromptList{}, upstream.ErrTransport
}
func (p *executionPeer) GetPrompt(context.Context, string, map[string]string) (upstream.GetPromptResult, error) {
	return upstream.GetPromptResult{}, upstream.ErrTransport
}
func (p *executionPeer) ListChanged() bool     { return true }
func (p *executionPeer) Close(context.Context) {}
func (p *executionPeer) CallTool(_ context.Context, name string, arguments json.RawMessage) (upstream.ToolResult, error) {
	if name != "lookup" || len(p.ledger.dispatched) != 1 {
		p.t.Fatal("tool called without its durable dispatch record")
	}
	p.calls <- arguments
	if p.scenario.cancel != nil {
		p.scenario.cancel()
	}
	if p.scenario.rpcErr != nil {
		return upstream.ToolResult{}, p.scenario.rpcErr
	}
	if p.scenario.callFails {
		return upstream.ToolResult{}, errors.New("response lost")
	}
	if p.scenario.result != nil {
		return cloneToolResult(*p.scenario.result), nil
	}
	return upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "original"}}, StructuredContent: json.RawMessage(`{"value":42}`), IsError: p.scenario.isError}, nil
}

type executionLedger struct {
	t                            *testing.T
	reservation                  *accounting.Reservation
	scenario                     executionScenario
	prior                        *accounting.RetainedCall
	settled, unknown, dispatched chan accounting.AttemptEvidence
	released                     chan struct{}
}

func (l *executionLedger) Reserve(context.Context, accounting.ReserveInput) (accounting.ReserveResult, error) {
	if l.prior != nil {
		return accounting.ReserveResult{Repeat: l.prior}, nil
	}
	return accounting.ReserveResult{Reservation: l.reservation}, nil
}
func (l *executionLedger) MarkDispatched(_ context.Context, _ *accounting.Reservation, evidence accounting.AttemptEvidence) error {
	if l.scenario.dispatchFails {
		return errors.New("dispatch record failed")
	}
	l.dispatched <- evidence
	l.prior = &accounting.RetainedCall{AttemptID: "attempt", DispatchID: "dispatch", Status: accounting.StatusDispatched}
	return nil
}
func (l *executionLedger) ReleaseUndispatched(context.Context, *accounting.Reservation) error {
	l.released <- struct{}{}
	return nil
}
func (l *executionLedger) RefuseUndispatched(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	l.released <- struct{}{}
	return nil
}
func (l *executionLedger) Settle(ctx context.Context, reservation *accounting.Reservation, evidence accounting.AttemptEvidence) error {
	if ctx.Err() != nil || reservation != l.reservation || len(l.settled) != 0 {
		l.t.Fatal("settlement must run once despite request cancellation")
	}
	l.settled <- evidence
	if l.scenario.settlementFails {
		return errors.New("settlement failed")
	}
	l.prior = &accounting.RetainedCall{AttemptID: "attempt", DispatchID: "dispatch", Status: evidence.Status}
	return nil
}
func (l *executionLedger) MarkUnknown(ctx context.Context, reservation *accounting.Reservation, evidence accounting.AttemptEvidence) error {
	if ctx.Err() != nil || reservation != l.reservation || len(l.unknown) != 0 {
		l.t.Fatal("uncertain outcome must be recorded despite request cancellation")
	}
	l.unknown <- evidence
	l.prior = &accounting.RetainedCall{AttemptID: "attempt", DispatchID: "dispatch", Status: accounting.StatusOutcomeUnknown}
	return nil
}

func TestWorkflowToolsReuseCallerRates(t *testing.T) {
	t.Parallel()
	policy := authority.AdmissionLimits{MaxConcurrency: new(int64(2)), DailyCostLimit: new("1"), TokensPerMinute: new(int64(5))}
	caller := authority.Authority{LookupID: "rotated", LimitLookupID: "stable", Policy: authority.KeyPolicy{RequestsPerMinute: new(int64(10))},
		BudgetGroup:           authority.BudgetGroupPolicy{ID: new("group"), Limits: policy},
		DelegationAgentLimits: &authority.DelegationAgentLimits{LookupID: "agent", Limits: policy}}
	reserve := func(run string) []string {
		var counters []string
		executor := Executor{limiter: executionLimiter{record: func(req admission.Request) {
			if req.Cost != nil || req.Rate.TokensPerMinute != nil {
				t.Fatal("tool rate reservation included spend or tokens")
			}
			counters = append(counters, req.Lookup)
		}}}
		if _, failure, _ := executor.reserveToolRate(t.Context(), CallRequest{Authority: caller, RunID: run}); failure != nil {
			t.Fatal(failure)
		}
		return counters
	}
	workflow := reserve("run")
	direct := reserve("")
	if len(workflow) != 2 || !slices.Equal(direct, append(workflow, "stable", limits.BudgetGroupLookup("group"), "agent")) {
		t.Fatal("workflow and direct tool counters", workflow, direct)
	}
}

type rateCommander struct {
	mu            sync.Mutex
	doCalls       int
	pipelineCalls int
	pipelineSizes []int
	denyLookup    string
	failLookup    string
	held          map[string]int
}

func (c *rateCommander) Do(_ context.Context, args ...string) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.doCalls++
	return c.execLocked(args)
}

func (c *rateCommander) Pipeline(_ context.Context, cmds ...[]string) ([]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pipelineCalls++
	c.pipelineSizes = append(c.pipelineSizes, len(cmds))
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		val, err := c.execLocked(cmd)
		if err != nil {
			replies[i] = err
		} else {
			replies[i] = val
		}
	}
	return replies, nil
}

func (c *rateCommander) execLocked(args []string) (any, error) {
	if len(args) < 4 {
		return nil, errors.New("unexpected command")
	}
	key := args[3]
	switch {
	case strings.HasSuffix(key, ":concurrency"):
		if c.held != nil {
			c.held[strings.TrimSuffix(key, ":concurrency")+":rate"]--
		}
		return int64(1), nil
	case strings.HasSuffix(key, ":rate") && len(args) >= 12:
		if c.failLookup != "" && strings.Contains(key, c.failLookup) {
			return nil, errors.New("valkey unavailable")
		}
		if c.denyLookup != "" && strings.Contains(key, c.denyLookup) {
			return []any{int64(2), int64(0), "rpm", int64(3000), int64(1), int64(0)}, nil
		}
		if c.held != nil {
			c.held[key]++
		}
		var expiry int64
		if args[8] != "0" {
			expiry = 1
		}
		return []any{int64(2), int64(1), "ok", int64(0), int64(5), expiry}, nil
	case strings.HasSuffix(key, ":rate"):
		if c.held != nil {
			c.held[key]--
		}
		return int64(1), nil
	default:
		return int64(1), nil
	}
}

func (c *rateCommander) roundTrips() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.doCalls + c.pipelineCalls
}

func (c *rateCommander) resetCounts() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.doCalls = 0
	c.pipelineCalls = 0
	c.pipelineSizes = nil
}

func newTestRateLimiter(tb testing.TB, cmd scripts.Commander) *admission.Limiter {
	tb.Helper()
	runner, err := scripts.NewRunner(cmd, "olp:test")
	if err != nil {
		tb.Fatal(err)
	}
	return admission.NewDurable(runner, nil)
}

func BenchmarkMCPToolRateAdmissionAndFinish(b *testing.B) {
	cmd := &rateCommander{}
	executor := Executor{
		limiter: newTestRateLimiter(b, cmd),
		log:     slog.New(slog.DiscardHandler),
	}
	policy := authority.AdmissionLimits{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))}
	req := CallRequest{
		Authority: authority.Authority{
			ID:                    "principal",
			LimitLookupID:         "keylookup1",
			Policy:                authority.KeyPolicy{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
			BudgetGroup:           authority.BudgetGroupPolicy{ID: new("group1"), Limits: policy},
			DelegationAgentLimits: &authority.DelegationAgentLimits{LookupID: "agentlookup1", Limits: policy},
		},
		Tool: routing.MCPToolsetTool{
			ServerID:             "server-1234",
			CallsPerMinute:       60,
			MaxConcurrency:       5,
			PerKeyCallsPerMinute: 30,
			PerKeyMaxConcurrency: 3,
		},
	}
	ctx := b.Context()
	cmd.resetCounts()
	b.ResetTimer()
	for b.Loop() {
		leases, failure, _ := executor.reserveToolRate(ctx, req)
		if failure != nil {
			b.Fatal(failure)
		}
		executor.finishLeases(ctx, leases, true)
	}
	b.StopTimer()
	b.ReportMetric(float64(cmd.roundTrips())/float64(b.N), "valkey-roundtrips/op")
}

func fullMCPToolRateRequest() CallRequest {
	policy := authority.AdmissionLimits{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))}
	return CallRequest{
		Authority: authority.Authority{
			ID:                    "principal",
			LimitLookupID:         "keylookup1",
			Policy:                authority.KeyPolicy{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
			BudgetGroup:           authority.BudgetGroupPolicy{ID: new("group1"), Limits: policy},
			DelegationAgentLimits: &authority.DelegationAgentLimits{LookupID: "agentlookup1", Limits: policy},
		},
		Tool: routing.MCPToolsetTool{
			ServerID:             "server-1234",
			CallsPerMinute:       60,
			MaxConcurrency:       5,
			PerKeyCallsPerMinute: 30,
			PerKeyMaxConcurrency: 3,
		},
	}
}

func TestReserveToolRateBatchesAndFinishesInSinglePipelines(t *testing.T) {
	t.Parallel()

	for _, dispatched := range []bool{true, false} {
		t.Run(fmt.Sprintf("dispatched=%t", dispatched), func(t *testing.T) {
			t.Parallel()
			cmd := &rateCommander{held: map[string]int{}}
			executor := Executor{limiter: newTestRateLimiter(t, cmd), log: slog.New(slog.DiscardHandler)}
			leases, failure, retryAfter := executor.reserveToolRate(t.Context(), fullMCPToolRateRequest())
			if failure != nil || retryAfter != 0 || len(leases) != 5 {
				t.Fatalf("reserveToolRate() = (%d leases, %+v, %v), want 5 leases and no failure", len(leases), failure, retryAfter)
			}
			if cmd.doCalls != 0 || cmd.pipelineCalls != 1 || !slices.Equal(cmd.pipelineSizes, []int{5}) {
				t.Fatalf("admission Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:1 sizes:[5]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
			}
			executor.finishLeases(t.Context(), leases, dispatched)
			if cmd.doCalls != 0 || cmd.pipelineCalls != 2 || !slices.Equal(cmd.pipelineSizes, []int{5, 5}) {
				t.Fatalf("after finishLeases Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:2 sizes:[5 5]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
			}
			for key, count := range cmd.held {
				if count != 0 {
					t.Errorf("unreleased rate hold for %s: %d", key, count)
				}
			}
		})
	}
}

func TestReserveToolRateErrorMappingAndPartialRefund(t *testing.T) {
	t.Parallel()

	t.Run("nil limiter", func(t *testing.T) {
		t.Parallel()
		executor := Executor{log: slog.New(slog.DiscardHandler)}
		leases, failure, retryAfter := executor.reserveToolRate(t.Context(), fullMCPToolRateRequest())
		if leases != nil || failure == nil || failure.Code != "limits_unavailable" || retryAfter != 0 {
			t.Fatalf("got (%v, %+v, %v), want limits_unavailable", leases, failure, retryAfter)
		}
	})

	t.Run("exceeded maps retry_after and refunds partial holds", func(t *testing.T) {
		t.Parallel()
		cmd := &rateCommander{denyLookup: "agentlookup1", held: map[string]int{}}
		executor := Executor{limiter: newTestRateLimiter(t, cmd), log: slog.New(slog.DiscardHandler)}
		leases, failure, retryAfter := executor.reserveToolRate(t.Context(), fullMCPToolRateRequest())
		if leases != nil || failure == nil || failure.Code != "tool_rate_limited" || retryAfter != 3*time.Second {
			t.Fatalf("got (%v, %+v, %v), want tool_rate_limited with 3s retry", leases, failure, retryAfter)
		}
		if cmd.doCalls != 0 || cmd.pipelineCalls != 2 || !slices.Equal(cmd.pipelineSizes, []int{5, 4}) {
			t.Fatalf("Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:2 sizes:[5 4]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
		}
		for key, count := range cmd.held {
			if count != 0 {
				t.Errorf("partial hold not refunded for %s: %d", key, count)
			}
		}
	})

	t.Run("backend error maps limits_unavailable and refunds partial holds", func(t *testing.T) {
		t.Parallel()
		cmd := &rateCommander{failLookup: "agentlookup1", held: map[string]int{}}
		executor := Executor{limiter: newTestRateLimiter(t, cmd), log: slog.New(slog.DiscardHandler)}
		leases, failure, retryAfter := executor.reserveToolRate(t.Context(), fullMCPToolRateRequest())
		if leases != nil || failure == nil || failure.Code != "limits_unavailable" || retryAfter != 0 {
			t.Fatalf("got (%v, %+v, %v), want limits_unavailable", leases, failure, retryAfter)
		}
		for key, count := range cmd.held {
			if count != 0 {
				t.Errorf("partial hold not refunded for %s: %d", key, count)
			}
		}
	})
}

type certifyTestPeer struct {
	tools []upstream.ListedTool
	err   error
}

func (p certifyTestPeer) Protocol() string { return messages.SupportedProtocols()[0] }
func (p certifyTestPeer) Capabilities() upstream.Capabilities {
	return upstream.Capabilities{Tools: true}
}
func (p certifyTestPeer) ListTools(context.Context, string) (upstream.ToolList, error) {
	if p.err != nil {
		return upstream.ToolList{}, p.err
	}
	return upstream.ToolList{Tools: p.tools}, nil
}
func (p certifyTestPeer) CallTool(context.Context, string, json.RawMessage) (upstream.ToolResult, error) {
	return upstream.ToolResult{}, upstream.ErrTransport
}
func (p certifyTestPeer) ListResources(context.Context, string) (upstream.ResourceList, error) {
	return upstream.ResourceList{}, upstream.ErrTransport
}
func (p certifyTestPeer) ListResourceTemplates(context.Context, string) (upstream.ResourceTemplateList, error) {
	return upstream.ResourceTemplateList{}, upstream.ErrTransport
}
func (p certifyTestPeer) ReadResource(context.Context, string) (upstream.ReadResourceResult, error) {
	return upstream.ReadResourceResult{}, upstream.ErrTransport
}
func (p certifyTestPeer) ListPrompts(context.Context, string) (upstream.PromptList, error) {
	return upstream.PromptList{}, upstream.ErrTransport
}
func (p certifyTestPeer) GetPrompt(context.Context, string, map[string]string) (upstream.GetPromptResult, error) {
	return upstream.GetPromptResult{}, upstream.ErrTransport
}
func (p certifyTestPeer) ListChanged() bool     { return false }
func (p certifyTestPeer) Close(context.Context) {}

func TestCertifyTransportClassificationAndNoRecompile(t *testing.T) {
	peer := certifyTestPeer{tools: []upstream.ListedTool{
		{Name: "lookup", Description: "looks up records", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)},
	}}
	cat, err := upstream.CertifyCatalog(t.Context(), peer, nil)
	if err != nil {
		t.Fatalf("CertifyCatalog: %v", err)
	}

	// Matching pinned digest must certify with zero JSON Schema compilations.
	before := routing.ToolSchemaCompileCount()
	if got := certifyTransport(t.Context(), peer, nil, cat.Digest); got != sessions.Certified {
		t.Fatalf("certifyTransport(match) = %v, want Certified", got)
	}
	if after := routing.ToolSchemaCompileCount(); after != before {
		t.Fatalf("certifyTransport compiled %d schemas on matching pinned digest, want 0", after-before)
	}

	// Full Executor.Execute must also perform zero schema compilations on matching digest.
	fixture := newExecutionFixture(t, executionScenario{})
	beforeExec := routing.ToolSchemaCompileCount()
	execRes := fixture.executor.Execute(t.Context(), fixture.request)
	if _, ok := execRes.Outcome.(Completed); !ok {
		t.Fatalf("Execute outcome = %+v, want Completed", execRes)
	}
	if afterExec := routing.ToolSchemaCompileCount(); afterExec != beforeExec {
		t.Fatalf("Executor.Execute compiled %d schemas on matching pinned digest, want 0", afterExec-beforeExec)
	}

	// Valid drifted catalog classifies as Drifted.
	drifted := certifyTestPeer{tools: []upstream.ListedTool{
		{Name: "lookup", Description: "changed", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}}
	if got := certifyTransport(t.Context(), drifted, nil, cat.Digest); got != sessions.Drifted {
		t.Fatalf("certifyTransport(drifted) = %v, want Drifted", got)
	}

	// Invalid JSON Schema classifies as Invalid (not Drifted).
	invalid := certifyTestPeer{tools: []upstream.ListedTool{
		{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"$ref":"https://example.com/bad.json"}}}`)},
	}}
	if got := certifyTransport(t.Context(), invalid, nil, cat.Digest); got != sessions.Invalid {
		t.Fatalf("certifyTransport(invalid schema) = %v, want Invalid", got)
	}

	// Escaped credential reflection classifies as Invalid.
	reflected := certifyTestPeer{tools: []upstream.ListedTool{
		{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string","default":"tok\u002den"}}}`)},
	}}
	refCat, err := upstream.CertifyCatalog(t.Context(), reflected, nil)
	if err != nil {
		t.Fatalf("CertifyCatalog(reflected): %v", err)
	}
	if got := certifyTransport(t.Context(), reflected, []byte("tok-en"), refCat.Digest); got != sessions.Invalid {
		t.Fatalf("certifyTransport(reflected) = %v, want Invalid", got)
	}
}

func BenchmarkCertify(b *testing.B) {
	ctx := context.Background()

	b.Run("StandardMCP128", func(b *testing.B) {
		tools := make([]upstream.ListedTool, 128)
		for i := range 128 {
			tools[i] = upstream.ListedTool{
				Name:        fmt.Sprintf("tool_%03d", i),
				Description: fmt.Sprintf("Performs operation %d", i),
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1,"maximum":100},"tags":{"type":"array","items":{"type":"string"}}},"required":["id"]}`),
			}
		}
		peer := certifyTestPeer{tools: tools}
		cat, err := upstream.CertifyCatalog(ctx, peer, nil)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if got := certifyTransport(ctx, peer, nil, cat.Digest); got != sessions.Certified {
				b.Fatalf("certifyTransport = %v, want Certified", got)
			}
		}
	})

	b.Run("OpenAPI128", func(b *testing.B) {
		ops := make([]routing.MCPOpenAPIOperation, 128)
		for i := range 128 {
			ops[i] = routing.MCPOpenAPIOperation{
				ToolName:    fmt.Sprintf("op_%03d", i),
				Method:      http.MethodGet,
				Path:        fmt.Sprintf("/v1/items/%d/{id}", i),
				Description: fmt.Sprintf("Get item %d", i),
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1,"maximum":100}},"required":["id"]}`),
				Parameters:  []routing.MCPOpenAPIParameter{{PropertyName: "id", Name: "id", In: "path", Required: true}},
			}
		}
		policy := &egress.Policy{
			AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
			PlainHTTPHosts:  []string{"127.0.0.1"},
		}
		dialer := upstream.NewDialer(policy, nil)
		peer, err := dialer(ctx, "http://127.0.0.1:8080", nil, upstream.TransportOptions{
			ClientName: "bench",
			Timeout:    time.Second,
			Transport:  routing.MCPOpenAPI,
			OpenAPI:    &routing.MCPOpenAPIBinding{Operations: ops},
		})
		if err != nil {
			b.Fatal(err)
		}
		defer peer.Close(ctx)
		cat, err := upstream.CertifyCatalog(ctx, peer, nil)
		if err != nil {
			b.Fatal(err)
		}
		if got := certifyTransport(ctx, peer, nil, cat.Digest); got != sessions.Certified {
			b.Fatalf("warmup certifyTransport = %v, want Certified", got)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if got := certifyTransport(ctx, peer, nil, cat.Digest); got != sessions.Certified {
				b.Fatalf("certifyTransport = %v, want Certified", got)
			}
		}
	})
}
