package batches

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

const role = "arn:aws:iam::123456789012:role/batch"

func storage() *connectors.BatchStorage {
	return &connectors.BatchStorage{InputURIPrefix: "s3://jobs/in/", OutputURIPrefix: "s3://jobs/out/", RoleARN: role}
}

func decoded[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

func TestAcceptedJobListProjection(t *testing.T) {
	t.Parallel()
	now := time.Unix(123456, 0)
	for _, raw := range []string{`{}`, `{"jobArn":""}`, `{"jobArn":42}`, `{`} {
		if _, err := acceptedJob(connectors.BatchBedrock, []byte(raw), now); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	accepted, err := acceptedJob(connectors.BatchBedrock, []byte(`{"jobArn":"provider-id","status":"Completed"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	record := upstream.CloudRecord{Dialect: connectors.BedrockBatchProfile, RouteModel: "route", UpstreamModel: "private", ProviderJob: accepted, InputURI: "s3://jobs/in/item", OutputURIPrefix: "s3://jobs/out/run/"}
	row := resources.Resource{ID: "local", UpstreamID: "provider-id", Metadata: kernel.MustJSON(record)}
	body, e := listed(&row)
	if e != nil {
		t.Fatal(e)
	}
	got := decoded[object](t, body)
	if got.Status != upstream.CloudQueued || got.CreatedAt != now.Unix() || got.CompletedAt != nil {
		t.Fatalf("submission state %s", body)
	}
	if got.ID != row.ID || got.Model != record.RouteModel || got.InputURI != record.InputURI || got.OutputURIPrefix != record.OutputURIPrefix || strings.Contains(string(body), "private") || strings.Contains(string(body), row.UpstreamID) {
		t.Fatalf("initial job %s", body)
	}
	for _, bad := range []json.RawMessage{
		json.RawMessage(`{}`),
		kernel.MustJSON(record.WithJob([]byte(`{"jobArn":"other","status":"Submitted"}`))),
		kernel.MustJSON(record.WithJob([]byte(`{"jobArn":"provider-id","status":"unknown"}`))),
		kernel.MustJSON(upstream.CloudRecord{Dialect: "other", ProviderJob: accepted}),
	} {
		if raw, e := listed(&resources.Resource{ID: row.ID, UpstreamID: row.UpstreamID, Metadata: bad}); e == nil || e.Status != 503 || e.Code != "provider_resource_unavailable" || len(raw) != 0 {
			t.Fatalf("metadata %s projected %s failure %v", bad, raw, e)
		}
	}
}

func TestCloudControlAddresses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		adapter connectors.BatchAdapter
		suffix  string
	}{
		{connectors.BatchBedrock, "/stop"}, {connectors.BatchVertex, ":cancel"},
	} {
		t.Run(string(tc.adapter), func(t *testing.T) {
			t.Parallel()
			cfg := connectors.Config{CloudProject: "project", CloudRegion: "us-east-1"}
			const id = "job/part?query"
			get, err := controlURL(cfg, tc.adapter, id, "")
			if err != nil || !strings.HasSuffix(get, "/"+url.PathEscape(id)) {
				t.Fatalf("lookup %s %v", get, err)
			}
			stop, err := controlURL(cfg, tc.adapter, id, cancelAction(tc.adapter))
			if err != nil || stop != get+tc.suffix {
				t.Fatalf("cancel %s %v", stop, err)
			}
			if _, err := controlURL(cfg, tc.adapter, "", cancelAction(tc.adapter)); err == nil {
				t.Fatal("cancel accepted empty job identifier")
			}
			if e := (surface{}).stop(t.Context(), nil, nil, cfg, tc.adapter, ""); e == nil || e.Status != 502 || e.Code != "upstream_error" {
				t.Fatalf("cancel error %v", e)
			}
		})
	}
}

func TestBatchOptionBoundaries(t *testing.T) {
	t.Parallel()
	const base = `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/",`
	for _, tc := range []struct {
		field, value string
		valid        bool
	}{
		{"timeout_hours", "1", true},
		{"timeout_hours", "720", true},
		{"timeout_hours", "721", false},
		{"timeout_hours", "1.5", false},
		{"display_name", string(kernel.MustJSON(strings.Repeat("界", 256))), true},
		{"display_name", string(kernel.MustJSON(strings.Repeat("界", 257))), false},
		{"display_name", "null", false},
	} {
		body := base + `"` + tc.field + `":` + tc.value + "}"
		_, e := validate([]byte(body), connectors.BatchBedrock, storage())
		if (e == nil) != tc.valid || e != nil && (e.Code != "invalid_value" || e.Param == nil || *e.Param != tc.field) {
			t.Fatalf("options %s error %v", body, e)
		}
	}
}

type batchRuntime struct{ kernel.Runtime }

func (batchRuntime) RoutingInputs() *signals.Inputs { return nil }

func (batchRuntime) Release() *release.Release { return nil }
func (batchRuntime) Authenticate(key string) (*authority.Authority, error) {
	return &authority.Authority{ID: "key", Policy: authority.KeyPolicy{Scopes: []string{"inference"}, AllowProviderState: key == "allowed"}}, nil
}

func TestBatchAdmissionBeforeStorage(t *testing.T) {
	t.Parallel()
	k := kernel.New(kernel.Options{Runtime: batchRuntime{}, Egress: &egress.Policy{}, Getenv: func(string) string { return "" }, Log: slog.New(slog.DiscardHandler)}, kernel.Config{MaxInFlight: 1})
	mux := http.NewServeMux()
	Register(Dependencies{Entry: k.Entry, Settle: k.Settle}, nil, mux, &resources.Store{})
	const path = "/native/" + connectors.BedrockBatchProfile + "/batch-jobs"
	for _, tc := range []struct {
		method, path, key string
		status            int
		code              string
	}{
		{"POST", path + "/local/cancel", "denied", 403, "provider_state_forbidden"},
		{"GET", path + "/local", "denied", 403, "provider_state_forbidden"},
		{"POST", path, "allowed", 400, "missing_required_parameter"},
		{"GET", path + "?limit=0", "allowed", 400, "invalid_value"},
		{"GET", path + "?after=foreign", "allowed", 400, "invalid_value"},
		{"GET", "/native/unknown/batch-jobs", "allowed", 404, "not_found"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("%s %s returned %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
}
