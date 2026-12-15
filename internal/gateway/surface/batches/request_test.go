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
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

const role = "arn:aws:iam::123456789012:role/batch"

func storage() *connectors.BatchStorage {
	return &connectors.BatchStorage{InputURIPrefix: "s3://jobs/in/", OutputURIPrefix: "s3://jobs/out/", RoleARN: role}
}

func TestRequestsStayInsideTheProviderStoragePrefixes(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body    string
		adapter connectors.BatchAdapter
		storage *connectors.BatchStorage
		code    string
		param   string
	}{
		"accepted":                    {body: `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/","display_name":"nightly 1.2","timeout_hours":2,"role_arn":"x"}`, adapter: connectors.BatchBedrock, storage: storage()},
		"input outside the prefix":    {body: `{"input_uri":"s3://jobs/other/a.jsonl","output_uri_prefix":"s3://jobs/out/run/"}`, adapter: connectors.BatchBedrock, storage: storage(), code: "storage_scope"},
		"input in another bucket":     {body: `{"input_uri":"s3://theirs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/"}`, adapter: connectors.BatchBedrock, storage: storage(), code: "storage_scope"},
		"output outside prefix":       {body: `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/in/run/"}`, adapter: connectors.BatchBedrock, storage: storage(), code: "storage_scope"},
		"provider without storage":    {body: `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/"}`, adapter: connectors.BatchBedrock, code: "storage_scope"},
		"missing input":               {body: `{"output_uri_prefix":"s3://jobs/out/run/"}`, adapter: connectors.BatchBedrock, storage: storage(), code: "missing_required_parameter", param: "input_uri"},
		"missing output":              {body: `{"input_uri":"s3://jobs/in/a.jsonl"}`, adapter: connectors.BatchBedrock, storage: storage(), code: "missing_required_parameter", param: "output_uri_prefix"},
		"display name with a newline": {body: `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/","display_name":"a\nb"}`, adapter: connectors.BatchBedrock, storage: storage(), code: "invalid_value", param: "display_name"},
		"timeout below the window":    {body: `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/","timeout_hours":0}`, adapter: connectors.BatchBedrock, storage: storage(), code: "invalid_value", param: "timeout_hours"},
		"timeout as text":             {body: `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/","timeout_hours":"24"}`, adapter: connectors.BatchBedrock, storage: storage(), code: "invalid_value", param: "timeout_hours"},
		"timeout on Vertex":           {body: `{"input_uri":"s3://jobs/in/a.jsonl","output_uri_prefix":"s3://jobs/out/run/","timeout_hours":24}`, adapter: connectors.BatchVertex, storage: storage(), code: "unsupported_parameter", param: "timeout_hours"},
		"not an object":               {body: `[]`, adapter: connectors.BatchBedrock, storage: storage(), code: "invalid_json"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			input, e := validate([]byte(c.body), c.adapter, c.storage)
			if c.code == "" {
				want := request{InputURI: "s3://jobs/in/a.jsonl", OutputURIPrefix: "s3://jobs/out/run/", DisplayName: "nightly 1.2", TimeoutHours: 2}
				if e != nil || input != want {
					t.Fatalf("validate = %+v, %v, want %+v", input, e, want)
				}
				return
			}
			if e == nil || e.Code != c.code {
				t.Fatalf("validate = %+v, %v, want code %s", input, e, c.code)
			}
			if c.param != "" && (e.Param == nil || *e.Param != c.param) {
				t.Fatalf("param = %v, want %s", e.Param, c.param)
			}
		})
	}
}

func decoded[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

func TestBedrockPlanNamesTheRoleModelAndOneIdempotencyTokenForTheJob(t *testing.T) {
	t.Parallel()
	pin := &kernel.Pin{Binding: pinned.Binding{Model: "provider-model", Provider: routing.Provider{Identity: config.Identity[string]{Kind: connectors.KindBedrock, ProfileID: "bedrock-batch-inference", ProfileRevision: connectors.ProfileRevision, CloudRegion: "us-east-1", BatchStorage: storage()}}}}
	input := request{InputURI: "s3://jobs/in/a.jsonl", OutputURIPrefix: "s3://jobs/out/run/", DisplayName: "nightly", TimeoutHours: 48}
	plan, err := planJob(pin, connectors.BatchBedrock, input)
	if err != nil {
		t.Fatal(err)
	}
	job := decoded[bedrockJob](t, plan.body)
	if job.JobName != "nightly" || job.RoleARN != role || job.ModelID != "provider-model" || job.TimeoutHours != 48 ||
		job.InputDataConfig.S3InputDataConfig.S3URI != input.InputURI || job.OutputDataConfig.S3OutputDataConfig.S3URI != input.OutputURIPrefix {
		t.Fatalf("job = %s", plan.body)
	}
	submission, ok := plan.submission.(batches.BedrockSubmission)
	if !ok || job.ClientRequestToken != plan.id.String() || submission.ClientRequestToken != plan.id.String() || string(submission.CreateBody) != string(plan.body) {
		t.Fatalf("token %q, plan id %s, submission %+v", job.ClientRequestToken, plan.id, plan.submission)
	}
	if plan.window.Hours() != 48 || !strings.HasSuffix(plan.endpoint, "/model-invocation-job") {
		t.Fatalf("window %s, endpoint %s", plan.window, plan.endpoint)
	}
}

func TestVertexPlanLabelsTheJobWithItsSubmissionAndDefaultsTheName(t *testing.T) {
	t.Parallel()
	pin := &kernel.Pin{Binding: pinned.Binding{Model: "models/provider-model", Provider: routing.Provider{Identity: config.Identity[string]{Kind: connectors.KindVertexAI, ProfileID: "vertex-batch-prediction", ProfileRevision: connectors.ProfileRevision, CloudRegion: "us-central1", CloudProject: "project-1"}}}}
	input := request{InputURI: "gs://jobs/in/a.jsonl", OutputURIPrefix: "gs://jobs/out/run/"}
	plan, err := planJob(pin, connectors.BatchVertex, input)
	if err != nil {
		t.Fatal(err)
	}
	job := decoded[vertexJob](t, plan.body)
	label := strings.ReplaceAll(plan.id.String(), "-", "")
	if job.DisplayName != "olp-"+label || job.Labels["olp_submission"] != label || plan.submission != (batches.VertexSubmission{Label: label}) {
		t.Fatalf("job = %s, submission %+v, want label %s", plan.body, plan.submission, label)
	}
	if job.Model != "publishers/google/models/provider-model" || len(job.InputConfig.GCSSource.URIs) != 1 || job.InputConfig.GCSSource.URIs[0] != input.InputURI ||
		job.OutputConfig.GCSDestination.OutputURIPrefix != input.OutputURIPrefix {
		t.Fatalf("job = %s", plan.body)
	}
	if plan.window != pinned.DefaultBatchCompletionWindow || !strings.HasSuffix(plan.endpoint, "/batchPredictionJobs") {
		t.Fatalf("window %s, endpoint %s", plan.window, plan.endpoint)
	}
	if _, err := planJob(&kernel.Pin{Binding: pinned.Binding{Model: "provider-model", Provider: routing.Provider{Identity: config.Identity[string]{Kind: connectors.KindVertexAI, ProfileID: "vertex-batch-prediction", ProfileRevision: connectors.ProfileRevision}}}}, connectors.BatchVertex, input); err == nil {
		t.Fatal("a Vertex provider without a project and location produced a job address")
	}
}

func TestProjectedJobsCarryTheGatewayIdentifierAndNoProviderResourceName(t *testing.T) {
	t.Parallel()
	const arn, path = "arn:aws:bedrock:us-east-1:123456789012:model-invocation-job/abc", "projects/project-1/locations/us-central1/batchPredictionJobs/42"
	job := upstream.CloudJob{ID: arn, Status: upstream.CloudStatus("failed"), CreatedAt: 7, Error: &upstream.CloudError{
		Code: "ValidationException", Message: "job " + arn + " and " + path + " failed: bad record",
	}}
	record := upstream.CloudRecord{Dialect: connectors.BedrockBatchProfile, RouteModel: "route", InputURI: "s3://jobs/in/a.jsonl", OutputURIPrefix: "s3://jobs/out/run/"}
	raw := project(job, "batch_local", record)
	if strings.Contains(string(raw), "arn:") || strings.Contains(string(raw), "batchPredictionJobs") {
		t.Fatalf("projection names a provider resource: %s", raw)
	}
	got := decoded[object](t, raw)
	if got.ID != "batch_local" || got.Model != "route" || got.Dialect != connectors.BedrockBatchProfile || got.Error == nil ||
		got.Error.Code != "ValidationException" || !strings.HasSuffix(got.Error.Message, "failed: bad record") {
		t.Fatalf("projection = %s", raw)
	}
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
