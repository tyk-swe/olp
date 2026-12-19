package anthropic

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func batchLine(customID, model string) string {
	return `{"custom_id":"` + customID + `","params":{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"max_tokens":10}}`
}

func TestListCursorAndContinuation(t *testing.T) {
	t.Parallel()
	kind := resources.KindAnthropicFile
	id := resources.LocalID(kind, uuid.New())
	next := pinned.RetainedListCursorPrefix + "token"
	for _, tc := range []struct{ query, param string }{
		{"limit=0", "limit"},
		{"limit=1001", "limit"},
		{"limit=1.5", "limit"},
		{"before_id=" + resources.LocalID(resources.KindAnthropicBatch, uuid.New()), "before_id"},
		{"after_id=" + id + "0", "after_id"},
		{"before_id=" + id + "&after_id=" + id, ""},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, e := listCursor(q, kind)
		if e == nil || e.Status != 400 || tc.param != "" && (e.Param == nil || *e.Param != tc.param) {
			t.Fatalf("query %s failure %v", tc.query, e)
		}
	}
	for _, direction := range []string{"before_id", "after_id"} {
		backwards := direction == "before_id"
		for _, anchor := range []string{id, next} {
			limit, before, cursor, e := listCursor(url.Values{direction: {anchor}, "limit": {"1000"}}, kind)
			if e != nil || cursor != anchor || (before != "") != backwards || backwards && before != anchor || limit != 1000 {
				t.Fatalf("cursor %q %q %d %v", before, cursor, limit, e)
			}
		}
		body := listBody([]json.RawMessage{kernel.MustJSON(map[string]string{"id": id})}, []string{id}, next, backwards)
		var page struct {
			First string `json:"first_id"`
			Last  string `json:"last_id"`
			More  bool   `json:"has_more"`
			Data  []struct{ ID string }
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		first, last := id, next
		if backwards {
			first, last = next, id
		}
		if !page.More || page.First != first || page.Last != last || len(page.Data) != 1 || page.Data[0].ID != id {
			t.Fatalf("page %s", body)
		}
	}
}

func TestFilesBetaBoundsAcrossHeaderLines(t *testing.T) {
	t.Parallel()
	line := strings.Repeat("a", 1024)
	for _, suffix := range []string{"", "z", "\r", "\n", "\x00"} {
		second := line + suffix
		if suffix != "" && suffix != "z" {
			second = suffix
		}
		e := validateFilesBeta(http.Header{"Anthropic-Beta": {line, second}})
		if (e == nil) != (suffix == "") || e != nil && (e.Param == nil || *e.Param != "anthropic-beta") {
			t.Fatalf("suffix %q failure %v", suffix, e)
		}
	}
}

type resourceRuntime struct{ kernel.Runtime }

func (resourceRuntime) Release() *release.Release      { return nil }
func (resourceRuntime) RoutingInputs() *signals.Inputs { return nil }
func (resourceRuntime) Authenticate(token string) (*authority.Authority, error) {
	return &authority.Authority{ID: "key", Policy: authority.KeyPolicy{Scopes: []string{"inference"}, AllowProviderState: token == "allowed"}}, nil
}

type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetReadDeadline(time.Time) error  { return nil }
func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func TestAnthropicResourceRefusals(t *testing.T) {
	t.Parallel()
	k := kernel.New(kernel.Options{Runtime: resourceRuntime{}, Log: slog.New(slog.DiscardHandler), Egress: &egress.Policy{}, Getenv: func(string) string { return "" }}, kernel.Config{MaxInFlight: 1, MaxBodyBytes: 4096})
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, k.Services.Log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = spool.Close() }()
	svc := resourcehttp.New(resourcehttp.Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle}, spool, staging.NewAdmission(spool.CapacityBytes()))
	mux := http.NewServeMux()
	Register(Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Infer: k.Inference.InferenceHandler}, svc, mux, &models.Handler{}, &resources.Store{}, spool)
	for _, tc := range []struct {
		method, path, key, beta, body string
		status                        int
		detail                        string
	}{
		{"GET", "files", "denied", "", "", 403, ""},
		{"GET", "files", "allowed", strings.Repeat("x", 2049), "", 400, "Anthropic-Beta"},
		{"GET", "messages/batches?limit=0", "allowed", "", "", 400, "limit"},
		{"GET", "files?before_id=a&after_id=b", "allowed", "", "", 400, "before_id"},
		{"POST", "files", "allowed", "", "", 400, "X-OLP-Route"},
		{"POST", "messages/batches", "allowed", "", `{"requests":[` + batchLine("a", "one") + "," + batchLine("b", "two") + `]}`, 400, "X-OLP-Route"},
	} {
		req := httptest.NewRequest(tc.method, "/anthropic/v1/"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-Api-Key", tc.key)
		req.Header.Set("Content-Type", "application/json")
		if tc.beta != "" {
			req.Header.Set("Anthropic-Beta", tc.beta)
		}
		w := deadlineRecorder{httptest.NewRecorder()}
		mux.ServeHTTP(w, req)
		var resp struct {
			Type  string
			Error struct{ Type, Message string }
		}
		if w.Code != tc.status || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Type != "error" || resp.Error.Type == "" || !strings.Contains(resp.Error.Message, tc.detail) {
			t.Fatalf("%s %s got %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
}
