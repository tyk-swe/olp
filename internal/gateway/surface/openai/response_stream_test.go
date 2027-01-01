package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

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
		"stream=false&stream=true",
		"stream=true&stream=false",
		"stream=true&stream=true",
		"stream=true&starting_after=0&starting_after=1",
		"stream=true&starting_after=0&starting_after=bad",
		"include_obfuscation=true&include_obfuscation=false",
		"include_obfuscation=false&include_obfuscation=false",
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
			stream := storedStream{
				surface:  h.surface,
				x:        x,
				resource: &resources.Resource{Kind: tc.kind},
				exchange: response.Exchange,
				writer:   &fault.StreamWriter{W: w, Family: wire.Responses, Committed: true},
			}
			seen := storedStreamStatus{}.after(tc.status)
			stream.settle(seen, tc.status)
			if bad := stream.end(t.Context(), nil, seen); bad != nil {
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

type failingResponseWriter struct {
	*httptest.ResponseRecorder
	failAfter int
	writes    int
}

func (f *failingResponseWriter) Write(p []byte) (int, error) {
	f.writes++
	if f.writes > f.failAfter {
		return 0, errors.New("broken pipe")
	}
	return f.ResponseRecorder.Write(p)
}

func parseResponsesErrorFrame(t *testing.T, body string) map[string]any {
	t.Helper()
	if strings.Count(body, "event: error\n") != 1 {
		t.Fatalf("expected 1 event: error frame, got body: %q", body)
	}
	_, rest, found := strings.Cut(body, "event: error\ndata: ")
	if !found {
		t.Fatalf("missing event: error data line in %q", body)
	}
	line, _, _ := strings.Cut(rest, "\n")
	var got map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &got); err != nil {
		t.Fatalf("invalid error JSON %q: %v", line, err)
	}
	return got
}

func TestStoredStreamCommittedMidStreamFailures(t *testing.T) {
	t.Parallel()
	const (
		upstreamID = "resp_upstream_secret_1"
		localID    = "resp_local_1"
		delta0     = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":2,\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"hello\"}\n\n"
		deltaBig   = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":3,\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"" + "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" + "\"}\n\n"
		wrongID    = "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":3,\"response\":{\"id\":\"resp_other\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"private-model\",\"output\":[]}}\n\n"
		completed  = "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":3,\"response\":{\"id\":\"" + upstreamID + "\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"private-model\",\"output\":[]}}\n\n"
		failedEv   = "event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":3,\"response\":{\"id\":\"" + upstreamID + "\",\"object\":\"response\",\"status\":\"failed\",\"model\":\"private-model\",\"error\":{\"code\":\"server_error\",\"message\":\"upstream failed\"}}}\n\n"
	)

	runStream := func(t *testing.T, ctx context.Context, w http.ResponseWriter, maxEventBytes int64, resID string, sseBody string) (*fault.Error, events.Envelope) {
		t.Helper()
		h := newPinnedProviderWithHandler(t, kernel.Options{}, nil, http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Type", "text/event-stream")
			_, _ = rw.Write([]byte(sseBody))
		}))
		if maxEventBytes > 0 {
			h.surface.kernel.Entry.Config.MaxEventBytes = maxEventBytes
		}
		x := storedResponseTestCall(t, h, w, &routing.Route{Slug: "public-route"})
		res := &resources.Resource{ID: resID, UpstreamID: upstreamID, Kind: resources.KindResponse, RouteSlug: "public-route"}
		bad := h.surface.streamStoredResponse(ctx, w, x, res, nil, h.pin, nil)
		return bad, storedResponseEnvelope(t, h)
	}

	t.Run("committed mid-stream EOF emits event: error with next sequence_number", func(t *testing.T) {
		t.Parallel()
		w := httptest.NewRecorder()
		bad, env := runStream(t, t.Context(), w, 0, localID, delta0)
		if bad != nil {
			t.Fatalf("expected nil fault after commit, got %v", bad)
		}
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected response code=%d headers=%v", w.Code, w.Header())
		}
		got := parseResponsesErrorFrame(t, w.Body.String())
		if got["type"] != "error" || got["code"] != "response_stream_incomplete" || got["sequence_number"] != float64(3) {
			t.Fatalf("unexpected error frame: %v", got)
		}
		if strings.Contains(w.Body.String(), upstreamID) || strings.Contains(w.Body.String(), "upstream-secret") {
			t.Fatalf("leaked private info in %q", w.Body.String())
		}
		if env.Status != http.StatusOK || !env.Committed || env.ErrorClass != "response_stream_incomplete" {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	})

	t.Run("committed projection error emits event: error with next sequence_number", func(t *testing.T) {
		t.Parallel()
		w := httptest.NewRecorder()
		bad, env := runStream(t, t.Context(), w, 0, localID, delta0+wrongID)
		if bad != nil {
			t.Fatalf("expected nil fault after commit, got %v", bad)
		}
		got := parseResponsesErrorFrame(t, w.Body.String())
		if got["type"] != "error" || got["code"] != "response_stream_incomplete" || got["sequence_number"] != float64(3) {
			t.Fatalf("unexpected error frame: %v", got)
		}
		if env.Status != http.StatusOK || !env.Committed {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	})

	t.Run("committed persistence refusal emits event: error with next sequence_number", func(t *testing.T) {
		t.Parallel()
		w := httptest.NewRecorder()
		// An invalid local resource ID causes ObserveResponseUsage to refuse persistence on the lifecycle event.
		bad, env := runStream(t, t.Context(), w, 0, "invalid_local_id", delta0+completed)
		if bad != nil {
			t.Fatalf("expected nil fault after commit, got %v", bad)
		}
		got := parseResponsesErrorFrame(t, w.Body.String())
		if got["type"] != "error" || got["code"] != "response_stream_incomplete" || got["sequence_number"] != float64(3) {
			t.Fatalf("unexpected error frame: %v", got)
		}
		if env.Status != http.StatusOK || !env.Committed {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	})

	t.Run("committed oversized frame emits event: error with next sequence_number", func(t *testing.T) {
		t.Parallel()
		w := httptest.NewRecorder()
		// Allow delta0 (~150 bytes) to commit, then reject deltaBig (~220 bytes).
		bad, env := runStream(t, t.Context(), w, int64(len(delta0)+10), localID, delta0+deltaBig)
		if bad != nil {
			t.Fatalf("expected nil fault after commit, got %v", bad)
		}
		got := parseResponsesErrorFrame(t, w.Body.String())
		if got["type"] != "error" || got["code"] != "response_stream_incomplete" || got["sequence_number"] != float64(3) {
			t.Fatalf("unexpected error frame: %v", got)
		}
		if env.Status != http.StatusOK || !env.Committed {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	})

	t.Run("committed timeout emits event: error with next sequence_number", func(t *testing.T) {
		t.Parallel()
		h := newPinnedProvider(t, nil, "")
		w := httptest.NewRecorder()
		x := storedResponseTestCall(t, h, w, &routing.Route{Slug: "public-route"})
		response, failure := h.surface.kernel.Retained.PinnedDo(t.Context(), x, h.pin, "GET", h.pin.Provider.Endpoint, nil, "")
		if failure != nil {
			t.Fatal(failure)
		}
		defer func() { _ = response.Body.Close() }()
		sw := &fault.StreamWriter{W: w, Family: wire.Responses}
		if err := sw.Emit([]byte(delta0)); err != nil {
			t.Fatal(err)
		}
		stream := storedStream{surface: h.surface, x: x, resource: &resources.Resource{Kind: resources.KindResponse}, exchange: response.Exchange, writer: sw}
		ctx, cancel := context.WithDeadline(t.Context(), h.surface.kernel.Entry.Now().Add(-1))
		defer cancel()
		if bad := stream.end(ctx, context.DeadlineExceeded, storedStreamStatus{}); bad != nil {
			t.Fatalf("expected nil fault after commit, got %v", bad)
		}
		got := parseResponsesErrorFrame(t, w.Body.String())
		if got["type"] != "error" || got["code"] != "gateway_timeout" || got["sequence_number"] != float64(3) {
			t.Fatalf("unexpected timeout error frame: %v", got)
		}
		env := storedResponseEnvelope(t, h)
		if env.Status != http.StatusOK || !env.Committed || env.ErrorClass != "gateway_timeout" {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	})

	t.Run("committed stream after response.failed omits duplicate event: error", func(t *testing.T) {
		t.Parallel()
		h := newPinnedProvider(t, nil, "")
		w := httptest.NewRecorder()
		x := storedResponseTestCall(t, h, w, &routing.Route{Slug: "public-route"})
		response, failure := h.surface.kernel.Retained.PinnedDo(t.Context(), x, h.pin, "GET", h.pin.Provider.Endpoint, nil, "")
		if failure != nil {
			t.Fatal(failure)
		}
		defer func() { _ = response.Body.Close() }()
		sw := &fault.StreamWriter{W: w, Family: wire.Responses}
		if err := sw.Emit([]byte(delta0)); err != nil {
			t.Fatal(err)
		}
		if err := sw.Emit([]byte(failedEv)); err != nil {
			t.Fatal(err)
		}
		stream := storedStream{surface: h.surface, x: x, resource: &resources.Resource{Kind: resources.KindResponse}, exchange: response.Exchange, writer: sw}
		seen := storedStreamStatus{}.after("failed")
		if bad := stream.end(t.Context(), &wire.UpstreamError{Message: "upstream failed"}, seen); bad != nil {
			t.Fatalf("expected nil fault after commit, got %v", bad)
		}
		if strings.Contains(w.Body.String(), "event: error\n") {
			t.Fatalf("unexpected duplicate event: error after response.failed: %q", w.Body.String())
		}
		env := storedResponseEnvelope(t, h)
		if env.Status != http.StatusOK || !env.Committed || env.ErrorClass != "upstream_response_failed" {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	})

	t.Run("client cancellation emits no synthetic error frame and settles as cancelled", func(t *testing.T) {
		t.Parallel()
		h := newPinnedProvider(t, nil, "")
		w := httptest.NewRecorder()
		x := storedResponseTestCall(t, h, w, &routing.Route{Slug: "public-route"})
		response, failure := h.surface.kernel.Retained.PinnedDo(t.Context(), x, h.pin, "GET", h.pin.Provider.Endpoint, nil, "")
		if failure != nil {
			t.Fatal(failure)
		}
		defer func() { _ = response.Body.Close() }()
		sw := &fault.StreamWriter{W: w, Family: wire.Responses}
		if err := sw.Emit([]byte(delta0)); err != nil {
			t.Fatal(err)
		}
		stream := storedStream{surface: h.surface, x: x, resource: &resources.Resource{Kind: resources.KindResponse}, exchange: response.Exchange, writer: sw}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if bad := stream.end(ctx, context.Canceled, storedStreamStatus{}); bad != nil {
			t.Fatalf("expected nil fault on cancel, got %v", bad)
		}
		if strings.Contains(w.Body.String(), "event: error\n") {
			t.Fatalf("unexpected event: error on cancel: %q", w.Body.String())
		}
		env := storedResponseEnvelope(t, h)
		if env.Status != 0 || !env.Committed || env.Outcome != "cancelled" {
			t.Fatalf("unexpected cancelled envelope: %+v", env)
		}
	})

	t.Run("ErrClientWrite emits no synthetic error frame and settles as cancelled", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		fw := &failingResponseWriter{ResponseRecorder: rec, failAfter: 1}
		bad, env := runStream(t, t.Context(), fw, 0, localID, delta0+deltaBig)
		if bad != nil {
			t.Fatalf("expected nil fault on ErrClientWrite, got %v", bad)
		}
		if strings.Contains(rec.Body.String(), "event: error\n") {
			t.Fatalf("unexpected event: error on ErrClientWrite: %q", rec.Body.String())
		}
		if env.Status != 0 || !env.Committed || env.Outcome != "cancelled" {
			t.Fatalf("unexpected cancelled envelope: %+v", env)
		}
	})
}
