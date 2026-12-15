package upstream

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	connectortransport "github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/tests/fixtures"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := fixtures.Files.ReadFile("vendors/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

type fixtureStage int

const (
	running fixtureStage = iota
	finished
	finishedUncounted
)

func TestVendorBatchFixturesDecode(t *testing.T) {
	gemini := func(body []byte) (Snapshot, error) {
		snapshot, err := decodeGeminiSnapshot(body)
		return snapshot, err
	}
	cloud := func(adapter connectors.BatchAdapter) func([]byte) (Snapshot, error) {
		return func(body []byte) (Snapshot, error) {
			job, err := DecodeCloudJob(adapter, body)
			return job.snapshot(body), err
		}
	}
	managed := func(adapter connectors.BatchAdapter) func([]byte) (Snapshot, error) {
		return func(body []byte) (Snapshot, error) { return decodeManagedSnapshot(adapter, body) }
	}
	snapshots := []struct {
		fixture string
		decode  func([]byte) (Snapshot, error)
		stage   fixtureStage
	}{
		{"anthropic/batch.in_progress.json", decodeAnthropicBatch, running},
		{"anthropic/batch.ended.json", decodeAnthropicBatch, finished},
		{"gemini/batch.running.json", gemini, running},
		{"gemini/batch.succeeded.file.json", gemini, finished},
		{"gemini/batch.succeeded.inline.json", gemini, finished},
		{"vertex/job.running.json", cloud(connectors.BatchVertex), running},
		{"vertex/job.succeeded.json", cloud(connectors.BatchVertex), finished},
		{"bedrock/job.running.json", cloud(connectors.BatchBedrock), running},
		{"bedrock/job.succeeded.json", cloud(connectors.BatchBedrock), finished},
		{"together/batch.job.json", managed(connectors.BatchTogether), finishedUncounted},
		{"mistral/batch.job.json", managed(connectors.BatchMistral), finished},
	}
	for _, c := range snapshots {
		snapshot, err := c.decode(fixture(t, c.fixture))
		if err != nil {
			t.Errorf("%s: %v", c.fixture, err)
			continue
		}
		terminal := c.stage != running
		if snapshot.ID == "" || snapshot.Terminal != terminal || terminal && (snapshot.OutputFileID == "" || (snapshot.Expected != nil) != (c.stage == finished)) {
			t.Errorf("%s: id %q terminal %v output %q expected %v", c.fixture, snapshot.ID, snapshot.Terminal, snapshot.OutputFileID, snapshot.Expected)
		}
	}

	const model = "fixture-model"
	results := []struct {
		fixture string
		parse   LineParser
	}{
		{"anthropic/batch.results.jsonl", func(line []byte, _ int64) (batches.Result, error) { return parseAnthropicLine(line, model) }},
		{"gemini/batch.results.jsonl", func(line []byte, _ int64) (batches.Result, error) { return parseGeminiLine(line, model) }},
		{"vertex/predictions.jsonl", func(line []byte, number int64) (batches.Result, error) {
			return parseVertexLine(line, gcsObject{Name: "out/predictions.jsonl", Generation: "1"}, number, model)
		}},
		{"together/batch.output.jsonl", func(line []byte, _ int64) (batches.Result, error) {
			return parseLine(line, "/v1/chat/completions", false)
		}},
		{"together/batch.error.jsonl", func(line []byte, _ int64) (batches.Result, error) {
			return parseLine(line, "/v1/chat/completions", true)
		}},
		{"mistral/batch.output.jsonl", func(line []byte, _ int64) (batches.Result, error) {
			return parseLine(line, "/v1/chat/completions", false)
		}},
		{"mistral/batch.error.jsonl", func(line []byte, _ int64) (batches.Result, error) {
			return parseLine(line, "/v1/chat/completions", true)
		}},
	}
	for _, c := range results {
		seen := map[string]bool{}
		for i, line := range bytes.Split(bytes.TrimSpace(fixture(t, c.fixture)), []byte("\n")) {
			result, err := c.parse(line, int64(i+1))
			if err != nil {
				t.Errorf("%s line %d: %v", c.fixture, i+1, err)
				continue
			}
			if result.CustomID == "" || seen[result.CustomID] || !settles(result) {
				t.Errorf("%s line %d: %+v", c.fixture, i+1, result)
			}
			seen[result.CustomID] = true
		}
	}

	manifest, err := parseBedrockManifest(fixture(t, "bedrock/manifest.json.out"))
	if err != nil || manifest.Kind != batches.ResultAggregate || !manifest.Usage.Batch || manifest.Usage.InputTokens == nil {
		t.Errorf("bedrock manifest: %+v, err %v", manifest, err)
	}
}

func settles(result batches.Result) bool {
	switch result.Kind {
	case batches.ResultSucceeded:
		return result.Usage.Evidence.Observed() && result.Usage.InputTokens != nil && *result.Usage.InputTokens > 0
	case batches.ResultErrored, batches.ResultCancelled, batches.ResultExpired:
		return result.ErrorClass != ""
	default:
		return false
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVertexReconcilePagination(t *testing.T) {
	t.Parallel()
	const label = "submission-1"
	const token = "next+/=&page"
	job := func(id, submission string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"name":"projects/test-project/locations/us-central1/batchPredictionJobs/%s","state":"JOB_STATE_RUNNING","labels":{"olp_submission":%q}}`, id, submission))
	}
	type page struct {
		Jobs []json.RawMessage `json:"batchPredictionJobs,omitempty"`
		Next string            `json:"nextPageToken,omitempty"`
	}
	match := job("job-1", label)
	other := job("other", "submission-2")
	capped := make([]page, maxListPages)
	for i := range capped {
		capped[i] = page{Next: fmt.Sprintf("page-%d", i+2)}
	}
	capped[0].Jobs = []json.RawMessage{match}
	tests := []struct {
		name  string
		pages []page
		ids   []string
		err   error
	}{
		{"match after empty page", []page{{Next: token}, {Jobs: []json.RawMessage{other, match}}}, []string{"job-1"}, nil},
		{"two matches across pages", []page{{Jobs: []json.RawMessage{match}, Next: token}, {Jobs: []json.RawMessage{job("job-2", label)}}}, []string{"job-1", "job-2"}, nil},
		{"exhausted without a match", []page{{Next: token}, {Jobs: []json.RawMessage{other}}}, nil, nil},
		{"stalled cursor", []page{{Next: token}, {Next: token}}, nil, errListCursor},
		{"page limit with a partial match", capped, nil, errListPageLimit},
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privateKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	secret, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "batch@test-project.iam.gserviceaccount.com",
		"private_key": string(privateKey), "token_uri": "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{}
	tokenClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"access_token":"vertex-test-token","token_type":"Bearer","expires_in":3600}`)),
		}, nil
	})}
	auth := connectortransport.NewBillingAuth(policy, tokenClient, func(string) string { return "" })
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader, _ := New(auth, policy).For(connectors.BatchVertex)
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if calls >= len(tc.pages) {
					t.Fatalf("unexpected list request %d", calls+1)
				}
				query := r.URL.Query()
				wantToken := ""
				if calls > 0 {
					wantToken = tc.pages[calls-1].Next
				}
				if query.Get("pageToken") != wantToken || query.Has("pageToken") != (calls > 0) ||
					query.Get("filter") != `labels.olp_submission="`+label+`"` || query.Get("pageSize") != fmt.Sprint(listPageSize) {
					t.Fatalf("list request %d: unexpected query %s", calls+1, query.Encode())
				}
				body, err := json.Marshal(tc.pages[calls])
				if err != nil {
					t.Fatal(err)
				}
				calls++
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})}
			config := connectors.Config{Kind: connectors.KindVertexAI, ProfileID: "vertex-batch-prediction", ProfileRevision: connectors.ProfileRevision, AuthMode: connectors.AuthServiceAccount, CloudProject: "test-project", CloudRegion: "us-central1"}
			settlement := batches.Settlement{Intent: batches.Intent{Submission: batches.VertexSubmission{Label: label}}}
			matches, err := reader.Reconcile(t.Context(), settlement, Target{Client: client, Config: config, Secret: secret}, nil)
			var ids []string
			for _, match := range matches {
				ids = append(ids, match.ID)
			}
			if !errors.Is(err, tc.err) || !slices.Equal(ids, tc.ids) || calls != len(tc.pages) {
				t.Fatalf("got jobs %v, error %v after %d requests; want jobs %v, error %v after %d requests", ids, err, calls, tc.ids, tc.err, len(tc.pages))
			}
		})
	}
}

func describeManifest(manifest string) (string, error) {
	result, err := parseBedrockManifest([]byte(manifest))
	if err != nil {
		return "rejected", err
	}
	complete := result.Usage.Evidence == usage.EvidenceObservedComplete
	return fmt.Sprintf("%d %d complete=%t", *result.Usage.InputTokens, *result.Usage.OutputTokens, complete), nil
}

func TestBedrockManifestUsage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ manifest, want string }{
		"all records processed": {`{"totalRecordCount":2,"processedRecordCount":2,"inputTokenCount":3,"outputTokenCount":2}`,
			"3 2 complete=true"},
		"records outstanding": {`{"totalRecordCount":3,"processedRecordCount":2,"inputTokenCount":3,"outputTokenCount":2}`,
			"3 2 complete=false"},
		"quoted counts": {`{"totalRecordCount":"2","processedRecordCount":"2","inputTokenCount":"9007199254740993","outputTokenCount":"2"}`,
			"9007199254740993 2 complete=true"},
		"more processed than total": {`{"totalRecordCount":1,"processedRecordCount":2,"inputTokenCount":3,"outputTokenCount":2}`, "rejected"},
		"output missing":            {`{"totalRecordCount":2,"processedRecordCount":2,"inputTokenCount":3}`, "rejected"},
		"output null":               {`{"totalRecordCount":2,"processedRecordCount":2,"inputTokenCount":3,"outputTokenCount":null}`, "rejected"},
		"negative input":            {`{"totalRecordCount":2,"processedRecordCount":2,"inputTokenCount":-1,"outputTokenCount":2}`, "rejected"},
		"fractional input":          {`{"totalRecordCount":2,"processedRecordCount":2,"inputTokenCount":1.5,"outputTokenCount":2}`, "rejected"},
		"sum overflows":             {`{"totalRecordCount":2,"processedRecordCount":2,"inputTokenCount":9223372036854775807,"outputTokenCount":1}`, "rejected"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, err := describeManifest(tc.manifest); got != tc.want {
				t.Fatalf("manifest = %s, want %s, %v", got, tc.want, err)
			}
		})
	}
}

func TestBatchOutputAppearsAfterAnErrorFile(t *testing.T) {
	policy := &egress.Policy{}
	reader, _ := New(connectortransport.NewAuth(policy, func(string) string { return "" }), policy).For(connectors.BatchOpenAI)
	errorFile := fixture(t, "together/batch.error.jsonl")
	outputFile := fixture(t, "together/batch.output.jsonl")
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		file := errorFile
		if strings.Contains(r.URL.Path, "/files/file-out/") {
			file = outputFile
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(file)), ContentLength: int64(len(file))}, nil
	})}
	target := Target{Config: connectors.Config{Kind: connectors.KindOpenAI, ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision, AuthMode: connectors.AuthNone, Endpoint: "https://example.com/v1"}, Client: client}
	var cursor batches.Cursor
	var results []string
	commit := func(page []batches.Result, next batches.Cursor) error {
		for _, item := range page {
			results = append(results, item.CustomID)
		}
		cursor = next
		return nil
	}
	snapshot := Snapshot{Endpoint: "/v1/chat/completions", ErrorFileID: "file-err"}
	if finished, err := reader.ReadResults(t.Context(), target, snapshot, cursor, commit); err != nil || finished {
		t.Fatalf("early error file: finished %t, error %v", finished, err)
	}
	snapshot.Terminal, snapshot.OutputFileID = true, "file-out"
	first := bytes.Clone(outputFile)
	outputFile = append(bytes.Clone(first), '{')
	if finished, err := reader.ReadResults(t.Context(), target, snapshot, cursor, commit); err == nil || finished || !slices.Equal(results, []string{"request-error", "request-1"}) {
		t.Fatalf("malformed late output: finished %t, error %v, committed %v", finished, err, results)
	}
	second := bytes.Replace(first, []byte("request-1"), []byte("request-2"), 1)
	outputFile = second
	if finished, err := reader.ReadResults(t.Context(), target, snapshot, cursor, commit); !errors.Is(err, batches.ErrCursorConflict) || finished || len(results) != 2 {
		t.Fatalf("rewritten late output: finished %t, error %v, committed %v", finished, err, results)
	}
	outputFile = append(bytes.Clone(first), second...)
	if finished, err := reader.ReadResults(t.Context(), target, snapshot, cursor, commit); err != nil || !finished {
		t.Fatalf("repaired late output: finished %t, error %v", finished, err)
	}
	if !slices.Equal(results, []string{"request-error", "request-1", "request-2"}) {
		t.Fatalf("unexpected committed results %v", results)
	}
}

func TestBatchModerationSettlesWithoutTokenCounters(t *testing.T) {
	t.Parallel()
	line := []byte(`{"custom_id":"m1","response":{"status_code":200,"body":{"results":[{"flagged":false,"categories":{"fixture":false},"category_scores":{"fixture":0.01}}]}}}`)
	for _, endpoint := range []string{"/v1/moderations", "/moderations"} {
		result, err := parseLine(line, endpoint, false)
		if err != nil || result.Kind != batches.ResultSucceeded || result.Usage.Evidence != usage.EvidenceUnobservedComplete {
			t.Errorf("%s returned %s with evidence %v (%v)", endpoint, result.Kind, result.Usage.Evidence, err)
		}
	}
}

func TestSubmissionSearch(t *testing.T) {
	t.Parallel()

	fetch := func(token string, index int) ([]Snapshot, string, error) {
		switch {
		case token == "" && index == 0:
			return []Snapshot{{ID: "skip"}, {ID: "known"}, {ID: "a"}}, "next", nil
		case token == "next" && index == 1:
			return []Snapshot{{ID: "b"}, {ID: "extra"}}, "unused", nil
		default:
			t.Fatalf("unexpected page %q %d", token, index)
			return nil, "", nil
		}
	}
	matches := func(s Snapshot) bool { return s.ID != "skip" }
	got, err := findSubmission(t.Context(), func(_ context.Context, id string) (bool, error) {
		if id == "skip" || id == "extra" {
			t.Errorf("unnecessary lookup %s", id)
		}
		return id == "known", nil
	}, fetch, matches)
	if err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("ambiguous matches %+v %v", got, err)
	}
	if _, err := findSubmission(t.Context(), func(context.Context, string) (bool, error) { return false, context.Canceled }, fetch, matches); !errors.Is(err, context.Canceled) {
		t.Errorf("lookup failure %v", err)
	}
	visit := func(int) (bool, error) { return false, nil }
	if err := walkPages(func(string, int) ([]int, string, error) { return nil, "same", nil }, visit); !errors.Is(err, errListCursor) {
		t.Errorf("stuck pagination %v", err)
	}
	if err := walkPages(func(_ string, i int) ([]int, string, error) { return nil, fmt.Sprint(i), nil }, visit); !errors.Is(err, errListPageLimit) {
		t.Errorf("unbounded pagination %v", err)
	}
}

func TestManagedProjectionAndListing(t *testing.T) {
	t.Parallel()

	body := []byte(`{"job":{"id":"job","status":"COMPLETED","endpoint":"/v1/responses","input_files":["a","b"],"output_file":"out","error_file":"err","total_requests":"5","succeeded_requests":3,"failed_requests":2,"created_at":123}}`)
	projected, id, err := ProjectManagedBatch(connectors.BatchTogether, body, "24h")
	if err != nil || id != "job" {
		t.Fatalf("projection %s %v", projected, err)
	}
	s, err := decodeOpenAIBatch(projected)
	if err != nil || s.ID != id || s.InputFileID != "a" || s.OutputFileID != "out" || s.ErrorFileID != "err" ||
		!s.Terminal || s.Status != "completed" || *s.Expected != 5 || s.CreatedAt.Unix() != 123 {
		t.Errorf("projected %+v %v", s, err)
	}
	for _, bad := range []string{`{"id":"x","status":"unknown"}`, `{"id":"x","status":"completed","request_counts":{"total":-1}}`, `{"id":"x","status":"completed","created_at":"bad"}`} {
		if _, err := decodeOpenAIBatch([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	listing := []byte(`{"data":[{"id":"a"},{"id":"b"}],"has_more":true}`)
	if items, next, err := openAIListing(listing, 0); err != nil || next != "b" || len(items) != 2 {
		t.Errorf("cursor %q %v", next, err)
	}
	if _, next, err := mistralListing(listing, 2); err != nil || next != "3" {
		t.Errorf("page %q %v", next, err)
	}
	if _, _, err := openAIListing([]byte(`{"data":[{}],"has_more":true}`), 0); !errors.Is(err, errListCursor) {
		t.Errorf("missing cursor %v", err)
	}
}

func TestLineOutcomeAndEvidence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		line      string
		errorFile bool
		kind      batches.ResultKind
		complete  bool
	}{
		{`{"custom_id":"a","error":{"code":"BATCH_CANCELED"}}`, false, batches.ResultCancelled, true},
		{`{"custom_id":"a","response":{"status_code":400,"body":{"error":{"code":"batch_expired"}}},"error":{"code":"other"}}`, false, batches.ResultExpired, true},
		{`{"custom_id":"a","response":{"status_code":200,"body":null}}`, false, batches.ResultErrored, false},
		{`{"custom_id":"a","response":{"status_code":200,"body":{"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}}`, true, batches.ResultErrored, false},
	} {
		got, err := parseLine([]byte(tc.line), "/v1/responses", tc.errorFile)
		if err != nil || got.Kind != tc.kind || got.CustomID != "a" || got.Usage.Evidence.Complete() != tc.complete ||
			tc.errorFile && *got.Usage.InputTokens != 2 {
			t.Errorf("%s: %+v %v", tc.line, got, err)
		}
	}
	for _, line := range []string{"{}", `{"custom_id":"a","response":{"status_code":600}}`, `{"custom_id":"a","response":{"status_code":200,"body":[]}}`} {
		if _, err := parseLine([]byte(line), "/v1/responses", false); err == nil {
			t.Errorf("accepted %s", line)
		}
	}
}

func TestProviderResultConflicts(t *testing.T) {
	t.Parallel()

	for _, line := range []string{`{"key":"a","response":null}`, `{"key":"a","response":{},"error":{}}`, `{"error":{}}`} {
		if _, err := parseGeminiLine([]byte(line), "model"); !errors.Is(err, batches.ErrCursorConflict) {
			t.Errorf("%s: %v", line, err)
		}
	}
	if r, err := parseGeminiLine([]byte(`{"key":"a","error":{}}`), "model"); err != nil ||
		r.Kind != batches.ResultErrored || !r.Usage.Evidence.Complete() {
		t.Errorf("gemini %+v %v", r, err)
	}
	for status, kind := range map[string]batches.ResultKind{
		"errored":  batches.ResultErrored,
		"canceled": batches.ResultCancelled,
		"expired":  batches.ResultExpired,
	} {
		r, err := parseAnthropicLine(fmt.Appendf(nil, `{"custom_id":"a","result":{"type":%q}}`, status), "model")
		if err != nil || r.Kind != kind || !r.Usage.Evidence.Complete() || r.Usage.Evidence.Observed() {
			t.Errorf("%s: %+v %v", status, r, err)
		}
	}
	const batch = `{"id":"a","processing_status":"canceling","created_at":"2025-01-01T00:00:00Z","request_counts":{"processing":1,"succeeded":2,"errored":3,"expired":4,"canceled":5}}`
	if s, err := decodeAnthropicBatch([]byte(batch)); err != nil || s.Terminal || *s.Expected != 15 {
		t.Errorf("canceling %+v %v", s, err)
	}
	if _, err := decodeAnthropicBatch([]byte(strings.Replace(batch, `"processing":1`, `"processing":9223372036854775807`, 1))); err == nil {
		t.Error("accepted overflowing counts")
	}
	if _, err := parseVertexLine([]byte(`{"response":null}`), gcsObject{Name: "predictions.jsonl", Generation: "1"}, 1, "gemini-2.5-flash"); !errors.Is(err, ErrProviderConflict) {
		t.Errorf("vertex null response = %v, want %v", err, ErrProviderConflict)
	}
}

func TestCloudSettlementEvidence(t *testing.T) {
	t.Parallel()

	for _, counts := range []string{`"processedRecordCount":3,"inputTokenCount":1,"outputTokenCount":1`, `"processedRecordCount":1,"inputTokenCount":9223372036854775807,"outputTokenCount":1`, `"processedRecordCount":1`} {
		if _, err := parseBedrockManifest([]byte(`{"totalRecordCount":2,` + counts + "}")); !errors.Is(err, ErrProviderConflict) {
			t.Errorf("%s: %v", counts, err)
		}
	}
	objects := []gcsObject{{Name: "first#part", Generation: "1"}, {Name: "second", Generation: "2"}}
	for phase, start := range map[batches.Phase]int{batches.PhaseOutput: 0, batches.PhaseVertexDone: 1} {
		pending, err := vertexPending(objects, batches.Cursor{Phase: phase, File: "first#part#1"})
		if err != nil || !slices.Equal(pending, objects[start:]) {
			t.Errorf("%s: %v %v", phase, pending, err)
		}
	}
	if _, err := vertexPending(objects, batches.Cursor{File: "first#part#2"}); !errors.Is(err, batches.ErrCursorConflict) {
		t.Errorf("changed generation %v", err)
	}
}

func TestGeminiLifecycleAndRetainedMetadata(t *testing.T) {
	t.Parallel()

	body := []byte(`{
 "name":"batches/job","state":"JOB_STATE_RUNNING",
 "metadata":{"state":"BATCH_STATE_SUCCEEDED","input_config":{"file_name":"files/in"},
 "createTime":"1970-01-01T01:00:05.999+01:00","batchStats":{"requestCount":"0"}},
 "response":{"inlinedResponses":{"inlinedResponses":[{"key":"private"}]}},
 "error":{"code":400,"message":"private"}
 }`)
	s, err := decodeGeminiSnapshot(body)
	if err != nil || !s.Terminal || s.ID != "job" || s.InputFileID != "files/in" || s.OutputFileID != "inline:job" ||
		s.Expected == nil || *s.Expected != 0 || s.CreatedAt.Unix() != 5 {
		t.Fatalf("snapshot %+v %v", s, err)
	}
	metadata, err := GeminiMetadata(body, "model", "local", "files/in")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := DecodeGeminiLifecycle(metadata)
	if err != nil || kept.State != s.Status || kept.InputFile != s.InputFileID || bytes.Contains(metadata, []byte("private")) {
		t.Errorf("retained metadata %s %v", metadata, err)
	}
	for _, raw := range []string{`{"name":"batches/a/b","state":"JOB_STATE_RUNNING"}`, `{"name":"batches/a","state":"other"}`, `{"name":"a","state":"JOB_STATE_RUNNING","batchStats":{"requestCount":1.5}}`} {
		if _, err := decodeGeminiSnapshot([]byte(raw)); !errors.Is(err, ErrProviderConflict) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestFilesMetadataKeepsLocalIdentity(t *testing.T) {
	t.Parallel()

	adoption, err := FilesMetadata(connectors.BatchMistral, []byte(`{"id":"remote","local_input_file_id":"other","metadata":{"source":"provider"}}`), "model", "local", json.RawMessage(`{"source":"client"}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ID       string                  `json:"id"`
		Local    string                  `json:"local_input_file_id"`
		Adapter  connectors.BatchAdapter `json:"adapter"`
		Model    string                  `json:"upstream_model"`
		Metadata map[string]string       `json:"metadata"`
	}
	if err := json.Unmarshal(adoption.Metadata, &got); err != nil {
		t.Fatal(err)
	}
	if adoption.State != "validating" || got.ID != "" || got.Local != "local" ||
		got.Adapter != connectors.BatchMistral || got.Model != "model" || got.Metadata["source"] != "client" {
		t.Errorf("adoption %q %+v", adoption.State, got)
	}
}
