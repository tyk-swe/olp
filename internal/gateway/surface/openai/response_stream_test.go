package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type deadlineFailWriter struct {
	*httptest.ResponseRecorder
	ctx context.Context
}

func (w *deadlineFailWriter) Write([]byte) (int, error) {
	<-w.ctx.Done()
	return 0, io.ErrClosedPipe
}

func TestRetainedResponseStreamClassifiesDeadlineAndProtocolFailures(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		timeout, frame, writeFailure bool
	}{
		{"idle deadline", true, false, false},
		{"truncated stream", false, false, false},
		{"committed deadline", true, true, false},
		{"client write failure at deadline", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newPinnedProviderWithHandler(t, kernel.Options{}, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if tc.frame {
					_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"m\",\"content_index\":0,\"delta\":\"hello\"}\n\n")
				}
				_ = http.NewResponseController(w).Flush()
				if tc.timeout {
					<-r.Context().Done()
				}
			}))
			route := routing.Route{Slug: "team-chat", OverallTimeout: 150}
			recorder := httptest.NewRecorder()
			x := storedResponseTestCall(t, h, recorder, &route)
			ctx, cancel := h.surface.kernel.Retained.StateDeadline(t.Context(), &route)
			defer cancel()
			var writer http.ResponseWriter = recorder
			if tc.writeFailure {
				writer = &deadlineFailWriter{ResponseRecorder: recorder, ctx: ctx}
			}
			res := &resources.Resource{ID: uuid.NewString(), Kind: resources.KindResponse, UpstreamID: "response-local-fixture", RouteSlug: route.Slug}
			failure := h.surface.streamStoredResponse(ctx, writer, x, res, nil, h.pin, nil)

			code, status, class := "response_stream_incomplete", http.StatusBadGateway, kernel.ClassProtocol
			if tc.timeout {
				code, status, class = "gateway_timeout", http.StatusGatewayTimeout, kernel.ClassTimeout
			}
			if tc.frame {
				if failure != nil || recorder.Code != http.StatusOK {
					t.Fatalf("committed response: failure=%v status=%d", failure, recorder.Code)
				}
				outcome := "failure"
				envelopeStatus := http.StatusOK
				if tc.writeFailure {
					code, class, outcome, envelopeStatus = "client_cancelled", kernel.ClassCancelled, "cancelled", 0
				}
				env := storedResponseEnvelope(t, h)
				if env.ErrorClass != code || env.Outcome != outcome || env.Status != envelopeStatus || !env.Committed || len(env.Attempts) != 1 || env.Attempts[0].Class != class {
					t.Fatalf("terminal envelope=%+v", env)
				}
				if !tc.writeFailure && !strings.Contains(recorder.Body.String(), "hello") {
					t.Fatal("nonterminal frame was not delivered")
				}
			} else {
				if failure == nil || failure.Code != code || failure.Status != status {
					t.Fatalf("failure=%+v; want %d %s", failure, status, code)
				}
				h.surface.kernel.Entry.Refuse(x, recorder, failure)
				env := storedResponseEnvelope(t, h)
				if len(env.Attempts) != 1 || env.Attempts[0].Class != class {
					t.Fatalf("attempts=%+v; want %s", env.Attempts, class)
				}
			}

			if tc.timeout && ctx.Err() != context.DeadlineExceeded {
				t.Fatalf("route deadline did not expire: %v", ctx.Err())
			}
		})
	}
}

func TestStrictRetainedResponseSettlesAfterNativeValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, object, class string
	}{
		{"valid terminal result", `"response"`, kernel.ClassSuccess},
		{"invalid terminal result", `7`, kernel.ClassProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, err := pgxpool.New(t.Context(), "postgres://unused@127.0.0.1:1/unused")
			if err != nil {
				t.Fatal(err)
			}
			pool.Close()
			start := time.Now()
			var elapsed atomic.Int64
			deps := kernel.Options{
				Now:    func() time.Time { return start.Add(time.Duration(elapsed.Load())) },
				Stores: kernel.ResourceStores{Resources: resources.New(pool), Retained: resources.NewRetainedStore(pool)},
			}
			h := newPinnedProviderWithHandler(t, deps, nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"native-response\",\"object\":%s,\"status\":\"completed\",\"output\":[]}}\n\n", tc.object)
			}))
			k := h.surface.kernel
			p := h.pin
			p.Provider.VendorID = "openai"
			for range 30 {
				if h.services.OpenCircuits() != 0 {
					break
				}
				h.executor.RecordProviderHealth(p.Provider.ID, events.AttemptFact{Class: kernel.ClassProtocol}, false)
			}
			if h.services.OpenCircuits() != 1 {
				t.Fatal("circuit stayed closed after consecutive provider failures")
			}
			elapsed.Add(int64(health.CircuitOpenFor + time.Millisecond))
			route := routing.Route{Slug: "team-chat", OverallTimeout: 2000, Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}}
			recorder := httptest.NewRecorder()
			x := storedResponseTestCall(t, h, recorder, &route)
			ctx, cancel := k.Retained.StateDeadline(t.Context(), &route)
			defer cancel()
			if failure := k.Retained.ReserveStateAndSlot(ctx, x, x.Caller.Authority(), p, &route); failure != nil {
				t.Fatalf("could not claim half-open probe: %+v", failure)
			}
			if h.services.OpenCircuits() != 1 {
				t.Fatal("circuit did not enter half-open state")
			}
			res := &resources.Resource{ID: resources.LocalID(resources.KindStrictResponse, uuid.New()), Kind: resources.KindStrictResponse, UpstreamID: "native-response", RouteSlug: route.Slug}
			failure := h.surface.streamStoredResponse(ctx, recorder, x, res, nil, p, nil)
			if failure == nil || failure.Code != "response_stream_incomplete" {
				t.Fatalf("unexpected stream result: %+v", failure)
			}
			k.Entry.Refuse(x, recorder, failure)
			k.Settle.ResourceSettle(ctx, x, p)
			env := storedResponseEnvelope(t, h)
			if len(env.Attempts) != 1 || env.Attempts[0].Class != tc.class {
				t.Fatalf("unexpected attempt evidence: %+v", env.Attempts)
			}
			if open := h.services.OpenCircuits() != 0; open != (tc.class == kernel.ClassProtocol) {
				t.Fatalf("after settlement, circuit open=%v for %s", open, tc.class)
			}
			if tc.class == kernel.ClassProtocol {
				elapsed.Add(int64(health.CircuitOpenFor + time.Millisecond))
				next := storedResponseTestCall(t, h, httptest.NewRecorder(), &route)
				freshPin := &kernel.Pin{Binding: pinned.Binding{Provider: p.Provider, Target: p.Target, Model: p.Model, Slot: p.Slot}}
				if failure := k.Retained.ReserveStateAndSlot(ctx, next, next.Caller.Authority(), freshPin, &route); failure != nil {
					t.Fatalf("previous attempt did not release its probe: %+v", failure)
				}
				k.Settle.ResourceSettle(ctx, next, freshPin)
			}
		})
	}
}

func storedResponseTestCall(t *testing.T, h pinnedProvider, w http.ResponseWriter, route *routing.Route) *kernel.Run {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/responses/resp_local?stream=true", nil)
	x := h.surface.kernel.Entry.SessionCall(w, req, wire.Responses, "unary")
	h.surface.kernel.Entry.BindAuthority(x, authority.Authority{ID: uuid.NewString()})
	x.Plan.Leg.Route = route
	return x
}

func storedResponseEnvelope(t *testing.T, h pinnedProvider) events.Envelope {
	t.Helper()
	select {
	case env := <-h.finished:
		return env
	default:
		t.Fatal("no terminal envelope")
		return events.Envelope{}
	}
}

func TestResponseRetrievalControls(t *testing.T) {
	t.Parallel()
	q, stream, failure := responseRetrievalQuery("include[]=one&include[]=two&stream=true&starting_after=0&include_obfuscation=false")
	if failure != nil || !stream || q.Get("starting_after") != "0" || strings.Join(q["include[]"], ",") != "one,two" ||
		q.Get("include_obfuscation") != "false" {
		t.Fatalf("query %v %t %v", q, stream, failure)
	}
	for _, query := range []string{
		"stream=1",
		"stream=false&starting_after=1",
		"stream=true&starting_after=-1",
		"stream=true&starting_after=9223372036854775808",
		"include=ok&include=%0A",
		"include[]=",
		"include_obfuscation=no",
		"include=%zz",
		"include=" + strings.Repeat("x", 129),
	} {
		if _, _, bad := responseRetrievalQuery(query); bad == nil || bad.Code != "invalid_request" {
			t.Errorf("query %q returned %v", query, bad)
		}
	}
}

func TestStoredFrameProjectsOnlyBoundIdentities(t *testing.T) {
	t.Parallel()
	projection := refs.ResponseProjection{UpstreamID: "native", LocalID: "local", Route: "route", PreviousUpstream: "parent", PreviousLocal: "previous"}
	const prefix = "event: response.completed\ndata: "
	const frame = prefix + `{"type":"response.completed","response":{"id":"native","previous_response_id":"parent","model":"served","status":"completed","output":[]}}` + "\n\n"
	for _, tc := range []struct {
		name            string
		strict          bool
		resolve         func(string) string
		previous, model string
	}{
		{"strict", true, nil, "previous", "route"},
		{"unresolved", false, nil, "", "served"},
		{"resolved", false, func(id string) string { return "bound-" + id }, "bound-parent", "served"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := projectStoredResponseFrame([]byte(frame), projection, tc.strict, tc.resolve)
			var got struct {
				Response struct {
					ID, Model string
					Previous  *string `json:"previous_response_id"`
				}
			}
			if err != nil || !strings.HasPrefix(string(body), prefix) || json.Unmarshal(body[len(prefix):], &got) != nil ||
				got.Response.ID != "local" || got.Response.Model != tc.model {
				t.Fatalf("projected %s %v", body, err)
			}
			previous := got.Response.Previous
			if (previous == nil) != (tc.previous == "") || previous != nil && *previous != tc.previous {
				t.Fatalf("parent %s", body)
			}
		})
	}
	for _, bad := range []string{"missing data", prefix + "{", strings.Replace(frame, "native", "other", 1), strings.Replace(frame, "parent", "other", 1)} {
		if _, err := projectStoredResponseFrame([]byte(bad), projection, true, nil); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestStoredStreamTerminalSettlement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ status, kind, class string }{
		{"failed", resources.KindResponse, kernel.ClassUpstreamServer},
		{"incomplete", resources.KindStrictResponse, kernel.ClassProtocol},
		{"incomplete", resources.KindResponse, kernel.ClassSuccess},
	} {
		t.Run(tc.kind+"/"+tc.status, func(t *testing.T) {
			t.Parallel()
			h := newPinnedProvider(t, nil, "")
			w := httptest.NewRecorder()
			x := storedResponseTestCall(t, h, w, &routing.Route{Slug: "route"})
			response, failure := h.surface.kernel.Retained.PinnedDo(t.Context(), x, h.pin, "GET", h.pin.Provider.Endpoint, nil, "")
			if failure != nil {
				t.Fatal(failure)
			}
			defer func() { _ = response.Body.Close() }()
			stream := storedStream{surface: h.surface, x: x, resource: &resources.Resource{Kind: tc.kind}, exchange: response.Exchange}
			seen := storedStreamStatus{}.after(tc.status)
			stream.settle(seen, tc.status)
			if bad := stream.end(t.Context(), nil, true, seen); bad != nil {
				t.Fatal(bad)
			}
			env := storedResponseEnvelope(t, h)
			if len(env.Attempts) != 1 || env.Attempts[0].Class != tc.class || !env.Committed ||
				(env.ErrorClass == "response_incomplete") != (tc.class == kernel.ClassProtocol) {
				t.Fatalf("settlement %s %+v", env.ErrorClass, env.Attempts)
			}
		})
	}
}
