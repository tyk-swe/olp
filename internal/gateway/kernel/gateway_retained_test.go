package kernel

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func retainedHarness(t *testing.T, pool *pgxpool.Pool, spool *staging.Spool) *harness {
	t.Helper()
	return newStoredHarness(t, Config{}, SurfaceStores{
		ResourceStores: ResourceStores{Resources: resources.New(pool), Retained: resources.NewRetainedStore(pool)},
		Lifecycle:      resources.NewLifecycleStore(pool), Staging: spool,
	})
}

type failedFlushWriter struct{ *httptest.ResponseRecorder }

func (w failedFlushWriter) FlushError() error { return io.ErrClosedPipe }

func TestPinnedAcknowledgementRequiresFlush(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.mock.set("a", status(http.StatusNoContent, ""))
	p := testPinnedTarget(h, 0)
	route := routing.Route{Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}}
	x := &Run{Identity: Identity{id: uuid.NewString(), startedAt: time.Now(), release: h.rt.release}.identify(wire.GeminiInteractions, "", "", ""), Caller: Principal{actor: "api_key_resource", keyID: h.keyID}}
	x.Plan.Leg.Route = &route
	response, failure := h.gateway.Retained.PinnedDo(t.Context(), x, p, http.MethodDelete, p.Provider.Endpoint+"/interactions/native", nil, "")
	if failure != nil {
		t.Fatal(failure.Fault())
	}
	w := failedFlushWriter{httptest.NewRecorder()}
	defer func() { _ = response.Body.Close() }()
	response.Exchange.Complete(ClassSuccess)
	h.gateway.Settle.WriteStateJSONStatus(w, x, nil, http.StatusOK, response.Exchange)
	env := h.sink.last(t)
	if w.Code != http.StatusOK || env.Outcome != "cancelled" || env.ErrorClass != "client_delivery_failed" || len(env.Attempts) != 1 ||
		env.Attempts[0].Class != ClassSuccess || env.Attempts[0].Interaction == nil || env.Attempts[0].Interaction.ClientState != usage.ClientUnobserved {
		t.Fatalf("unexpected delete acknowledgement evidence, status=%d envelope=%+v attempts=%+v", w.Code, env, env.Attempts)
	}
}

func TestResourceListsRejectInvalidCursor(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://unused@127.0.0.1:1/unused")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	h := retainedHarness(t, pool, spool)
	for _, list := range []struct{ kind, other, path string }{
		{"batch", "file", "/v1/batches"},
		{"file", "batch", "/v1/files"},
	} {
		for _, tc := range []struct {
			name, cursor string
			status       int
			code, param  string
		}{
			{"missing separator", "not-an-id", 400, "invalid_value", "after"},
			{"malformed UUID", list.kind + "_not-a-uuid", 400, "invalid_value", "after"},
			{"wrong kind", resources.LocalID(list.other, uuid.New()), 400, "invalid_value", "after"},
			{"database failure", resources.LocalID(list.kind, uuid.New()), 500, "internal_error", ""},
		} {
			t.Run(list.kind+"/"+tc.name, func(t *testing.T) {
				response := h.do(t.Context(), http.MethodGet, list.path+"?after="+tc.cursor, fullKey, nil, nil)
				defer func() { _ = response.Body.Close() }()
				var body struct {
					Error struct {
						Code  string `json:"code"`
						Param string `json:"param"`
					} `json:"error"`
				}
				if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != tc.status || body.Error.Code != tc.code || body.Error.Param != tc.param {
					t.Errorf("cursor response = %d %#v, want %d %s at %s", response.StatusCode, body, tc.status, tc.code, tc.param)
				}
			})
		}
		t.Run(list.kind+"/trailing limit characters", func(t *testing.T) {
			response := h.do(t.Context(), http.MethodGet, list.path+"?limit=10abc", fullKey, nil, nil)
			defer func() { _ = response.Body.Close() }()
			var body struct {
				Error struct {
					Code  string `json:"code"`
					Param string `json:"param"`
				} `json:"error"`
			}
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != 400 || body.Error.Code != "invalid_value" || body.Error.Param != "limit" {
				t.Errorf("limit response = %d %#v, want 400 invalid_value at limit", response.StatusCode, body)
			}
		})
	}
}
