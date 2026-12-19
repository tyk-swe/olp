package openai

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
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
