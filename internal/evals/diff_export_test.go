package evals

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }

func TestParseDiffStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want string
		fail bool
	}{
		{raw: "", want: DiffStatusAll},
		{raw: "all", want: DiffStatusAll},
		{raw: "CHANGED", want: DiffStatusChanged},
		{raw: " regressed ", want: DiffStatusRegressed},
		{raw: "improved", want: DiffStatusImproved},
		{raw: "unchanged", want: DiffStatusUnchanged},
		{raw: "unknown", fail: true},
	} {
		got, err := ParseDiffStatus(tc.raw)
		if tc.fail {
			prob, ok := errors.AsType[*problem.Problem](err)
			if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "status" {
				t.Fatalf("ParseDiffStatus(%q) err = %v, want 422 problem on status", tc.raw, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("ParseDiffStatus(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}
}

func TestComputeRunDiffClassificationsAndFilters(t *testing.T) {
	t.Parallel()
	itemRegressed := ids.New()
	itemImproved := ids.New()
	itemUnchanged := ids.New()
	itemOutputChanged := ids.New()
	itemBaselineOnly := ids.New()
	itemCandidateOnly := ids.New()

	baseline := EvalRun{
		ID:               ids.New(),
		TotalItems:       5,
		PassedItems:      3,
		EstimatedCostUSD: 0.015,
		MeanLatencyMS:    floatPtr(200),
	}
	candidate := EvalRun{
		ID:               ids.New(),
		TotalItems:       5,
		PassedItems:      3,
		EstimatedCostUSD: 0.012,
		MeanLatencyMS:    floatPtr(160),
	}

	baselineRows := []EvalRunResultWithInput{
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: baseline.ID, ItemID: itemRegressed,
				Status: "passed", OutputText: "Paris", ExpectedOutput: "Paris",
				LatencyMS: intPtr(100), EstimatedCostUSD: floatPtr(0.003),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: true, Score: 1.0}},
			},
			Input: "Capital of France?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: baseline.ID, ItemID: itemImproved,
				Status: "failed", OutputText: "Lyon", ExpectedOutput: "Berlin",
				LatencyMS: intPtr(150), EstimatedCostUSD: floatPtr(0.003),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: false, Score: 0.0}},
			},
			Input: "Capital of Germany?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: baseline.ID, ItemID: itemUnchanged,
				Status: "passed", OutputText: "Rome", ExpectedOutput: "Rome",
				LatencyMS: intPtr(120), EstimatedCostUSD: floatPtr(0.003),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: true, Score: 1.0}},
			},
			Input: "Capital of Italy?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: baseline.ID, ItemID: itemOutputChanged,
				Status: "passed", OutputText: "Madrid!", ExpectedOutput: "Madrid",
				LatencyMS: intPtr(110), EstimatedCostUSD: floatPtr(0.003),
				GraderResults: []GraderResult{{Name: "rubric", Type: GraderLLMRubric, Passed: true, Score: 0.8}},
			},
			Input: "Capital of Spain?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: baseline.ID, ItemID: itemBaselineOnly,
				Status: "error", OutputText: "", ErrorMessage: "upstream timeout", ExpectedOutput: "Lisbon",
				LatencyMS: intPtr(500), EstimatedCostUSD: floatPtr(0.003),
			},
			Input: "Capital of Portugal?",
		},
	}

	candidateRows := []EvalRunResultWithInput{
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: candidate.ID, ItemID: itemRegressed,
				Status: "failed", OutputText: "Marseille", ExpectedOutput: "Paris",
				LatencyMS: intPtr(145), EstimatedCostUSD: floatPtr(0.002),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: false, Score: 0.0}},
			},
			Input: "Capital of France?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: candidate.ID, ItemID: itemImproved,
				Status: "passed", OutputText: "Berlin", ExpectedOutput: "Berlin",
				LatencyMS: intPtr(130), EstimatedCostUSD: floatPtr(0.002),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: true, Score: 1.0}},
			},
			Input: "Capital of Germany?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: candidate.ID, ItemID: itemUnchanged,
				Status: "passed", OutputText: "Rome", ExpectedOutput: "Rome",
				LatencyMS: intPtr(120), EstimatedCostUSD: floatPtr(0.002),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: true, Score: 1.0}},
			},
			Input: "Capital of Italy?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: candidate.ID, ItemID: itemOutputChanged,
				Status: "passed", OutputText: "Madrid", ExpectedOutput: "Madrid",
				LatencyMS: intPtr(105), EstimatedCostUSD: floatPtr(0.002),
				GraderResults: []GraderResult{{Name: "rubric", Type: GraderLLMRubric, Passed: true, Score: 0.95}},
			},
			Input: "Capital of Spain?",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: ids.New(), RunID: candidate.ID, ItemID: itemCandidateOnly,
				Status: "passed", OutputText: "Dublin", ExpectedOutput: "Dublin",
				LatencyMS: intPtr(95), EstimatedCostUSD: floatPtr(0.004),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: true, Score: 1.0}},
			},
			Input: "Capital of Ireland?",
		},
	}

	diff := ComputeRunDiff(baseline, baselineRows, candidate, candidateRows, DiffStatusAll)
	if diff.Summary.TotalItems != 6 || diff.Summary.SharedItems != 4 {
		t.Fatalf("unexpected totals: %+v", diff.Summary)
	}
	if diff.Summary.Regressed != 1 || diff.Summary.Improved != 1 || diff.Summary.Unchanged != 1 {
		t.Fatalf("unexpected shared counts: %+v", diff.Summary)
	}
	if diff.Summary.BaselineOnly != 1 || diff.Summary.CandidateOnly != 1 || diff.Summary.Unmatched != 2 {
		t.Fatalf("unexpected unmatched counts: %+v", diff.Summary)
	}
	// Changed includes regressed + improved + output/score changed + baseline_only + candidate_only = 5
	if diff.Summary.Changed != 5 {
		t.Fatalf("Changed = %d, want 5", diff.Summary.Changed)
	}
	if math.Abs(diff.Summary.CostDeltaUSD-(-0.003)) > 1e-9 {
		t.Fatalf("CostDeltaUSD = %v, want -0.003", diff.Summary.CostDeltaUSD)
	}
	if diff.Summary.MeanLatencyDeltaMS == nil || *diff.Summary.MeanLatencyDeltaMS != -40 {
		t.Fatalf("MeanLatencyDeltaMS = %v, want -40", diff.Summary.MeanLatencyDeltaMS)
	}
	if diff.Summary.PassRateDelta == nil || *diff.Summary.PassRateDelta != 0 {
		t.Fatalf("PassRateDelta = %v, want 0", diff.Summary.PassRateDelta)
	}

	// Verify item ordering and deltas
	if len(diff.Items) != 6 {
		t.Fatalf("len(Items) = %d, want 6", len(diff.Items))
	}
	reg := diff.Items[0]
	if reg.ItemID != itemRegressed || reg.Classification != DiffClassRegressed {
		t.Fatalf("item[0] = %+v, want regressed", reg)
	}
	if reg.LatencyDeltaMS == nil || *reg.LatencyDeltaMS != 45 {
		t.Fatalf("reg.LatencyDeltaMS = %v, want 45", reg.LatencyDeltaMS)
	}
	if len(reg.Graders) != 1 || reg.Graders[0].ScoreDelta == nil || *reg.Graders[0].ScoreDelta != -1.0 {
		t.Fatalf("reg.Graders = %+v, want score delta -1.0", reg.Graders)
	}

	// Verify status filters preserve full summary counts
	regOnly := ComputeRunDiff(baseline, baselineRows, candidate, candidateRows, DiffStatusRegressed)
	if len(regOnly.Items) != 1 || regOnly.Items[0].ItemID != itemRegressed {
		t.Fatalf("regressed filter returned %+v", regOnly.Items)
	}
	if regOnly.Summary.TotalItems != 6 || regOnly.Summary.Improved != 1 {
		t.Fatalf("regressed filter mutated summary: %+v", regOnly.Summary)
	}

	impOnly := ComputeRunDiff(baseline, baselineRows, candidate, candidateRows, DiffStatusImproved)
	if len(impOnly.Items) != 1 || impOnly.Items[0].ItemID != itemImproved {
		t.Fatalf("improved filter returned %+v", impOnly.Items)
	}

	changedOnly := ComputeRunDiff(baseline, baselineRows, candidate, candidateRows, DiffStatusChanged)
	if len(changedOnly.Items) != 5 {
		t.Fatalf("changed filter returned %d items, want 5", len(changedOnly.Items))
	}

	unchangedOnly := ComputeRunDiff(baseline, baselineRows, candidate, candidateRows, DiffStatusUnchanged)
	if len(unchangedOnly.Items) != 1 || unchangedOnly.Items[0].ItemID != itemUnchanged {
		t.Fatalf("unchanged filter returned %+v, want only the untouched item", unchangedOnly.Items)
	}
}

func TestWriteRunResultsCSVFormulaEscapingAndDynamicColumns(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	graders := []GraderConfig{
		{Name: "exact", Type: GraderExactMatch},
		{Name: "=evil_grader", Type: GraderLLMRubric},
	}
	rows := []EvalRunResultWithInput{
		{
			EvalRunResult: EvalRunResult{
				ID:               "res-1",
				RunID:            "run-1",
				ItemID:           "item-1",
				Status:           "failed",
				ExpectedOutput:   "+SUM(A1:A2)",
				OutputText:       "=CMD|' /C calc'!A0",
				LatencyMS:        intPtr(42),
				EstimatedCostUSD: floatPtr(0.0012),
				ErrorMessage:     "@alert",
				GraderResults: []GraderResult{
					{Name: "exact", Type: GraderExactMatch, Passed: false, Score: 0, Reason: "-1+1"},
					{Name: "=evil_grader", Type: GraderLLMRubric, Passed: true, Score: 0.9, Reason: " \t=HYPERLINK(\"http://x\")"},
				},
				CreatedAt: now,
			},
			Input: "\tmalicious input, with \"quotes\"\nand newline",
		},
	}

	var buf bytes.Buffer
	err := WriteRunResultsCSV(&buf, graders, func(yield func(EvalRunResultWithInput, error) bool) {
		for _, r := range rows {
			if !yield(r, nil) {
				return
			}
		}
	})
	if err != nil {
		t.Fatalf("WriteRunResultsCSV error: %v", err)
	}
	if !strings.Contains(buf.String(), "\r\n") {
		t.Fatal("expected RFC 4180 CRLF line endings")
	}

	parsed, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("csv.ReadAll error: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("got %d CSV rows, want 2", len(parsed))
	}
	header, record := parsed[0], parsed[1]
	if len(header) != 18 {
		t.Fatalf("got %d columns, want 18: %v", len(header), header)
	}
	// Check formula injection escaping across cells
	if record[4] != "'\tmalicious input, with \"quotes\"\nand newline" {
		t.Fatalf("input cell not sanitized: %q", record[4])
	}
	if record[5] != "'+SUM(A1:A2)" {
		t.Fatalf("expected_output cell not sanitized: %q", record[5])
	}
	if record[6] != "'=CMD|' /C calc'!A0" {
		t.Fatalf("output_text cell not sanitized: %q", record[6])
	}
	if record[9] != "'@alert" {
		t.Fatalf("error_message cell not sanitized: %q", record[9])
	}
	if record[12] != "false" || record[13] != "0" || record[14] != "'-1+1" {
		t.Fatalf("exact grader columns = %v", record[12:15])
	}
	if record[15] != "true" || record[16] != "0.9" || record[17] != "' \t=HYPERLINK(\"http://x\")" {
		t.Fatalf("rubric grader columns = %v", record[15:18])
	}
}

func TestWriteRunResultsJSONL(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	items := []EvalRunResultWithInput{
		{
			EvalRunResult: EvalRunResult{
				ID: "r1", RunID: "run-1", ItemID: "i1", Status: "passed",
				OutputText: "hello", ExpectedOutput: "hello",
				LatencyMS: intPtr(15), EstimatedCostUSD: floatPtr(0.001),
				GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: true, Score: 1}},
				CreatedAt:     now,
			},
			Input: "say hello",
		},
		{
			EvalRunResult: EvalRunResult{
				ID: "r2", RunID: "run-1", ItemID: "i2", Status: "error",
				ErrorMessage: "timeout", CreatedAt: now,
			},
		},
	}

	var buf bytes.Buffer
	err := WriteRunResultsJSONL(&buf, func(yield func(EvalRunResultWithInput, error) bool) {
		for _, item := range items {
			if !yield(item, nil) {
				return
			}
		}
	})
	if err != nil {
		t.Fatalf("WriteRunResultsJSONL error: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	var first, second EvalRunResultWithInput
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal line 1: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("unmarshal line 2: %v", err)
	}
	if first.ID != "r1" || first.Input != "say hello" || len(first.GraderResults) != 1 || second.ID != "r2" || second.GraderResults == nil {
		t.Fatalf("unexpected decoded JSONL rows: %+v, %+v", first, second)
	}
}

// fakeEvalQueryer supports LoadEvalRun and result listing queries for handler tests.
type fakeEvalQueryer struct {
	runs    map[string]EvalRun
	results map[string][]EvalRunResultWithInput
}

func (f *fakeEvalQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error {
		if !strings.Contains(sql, "FROM olp.eval_runs") {
			return errors.New("unexpected QueryRow SQL")
		}
		id, _ := args[0].(string)
		run, ok := f.runs[id]
		if !ok {
			return pgx.ErrNoRows
		}
		gradersRaw, _ := json.Marshal(run.Graders)
		*(dest[0].(*string)) = run.ID
		*(dest[1].(*string)) = run.ProjectID
		*(dest[2].(*string)) = run.DatasetID
		*(dest[3].(*string)) = run.PromptID
		*(dest[4].(*string)) = run.RevisionID
		*(dest[5].(*string)) = run.RouteSlug
		*(dest[6].(*[]byte)) = gradersRaw
		*(dest[7].(*int)) = run.MaxItems
		*(dest[8].(**float64)) = run.MaxCostUSD
		*(dest[9].(*string)) = run.Status
		*(dest[10].(*int)) = run.TotalItems
		*(dest[11].(*int)) = run.CompletedItems
		*(dest[12].(*int)) = run.PassedItems
		*(dest[13].(*int)) = run.FailedItems
		*(dest[14].(*int)) = run.ErrorItems
		*(dest[15].(*float64)) = run.EstimatedCostUSD
		*(dest[16].(**float64)) = run.MeanLatencyMS
		*(dest[17].(*string)) = run.ErrorMessage
		*(dest[18].(*time.Time)) = run.CreatedAt
		*(dest[19].(**time.Time)) = run.StartedAt
		*(dest[20].(**time.Time)) = run.CompletedAt
		return nil
	}}
}

type fakeResultRows struct {
	pgx.Rows
	items     []EvalRunResultWithInput
	withInput bool
	idx       int
}

func (r *fakeResultRows) Close()     {}
func (r *fakeResultRows) Err() error { return nil }
func (r *fakeResultRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeResultRows) Scan(dest ...any) error {
	item := r.items[r.idx-1]
	gradersRaw, _ := json.Marshal(item.GraderResults)
	*(dest[0].(*string)) = item.ID
	*(dest[1].(*string)) = item.RunID
	*(dest[2].(*string)) = item.ItemID
	*(dest[3].(*string)) = item.Status
	*(dest[4].(*string)) = item.OutputText
	*(dest[5].(*string)) = item.ExpectedOutput
	*(dest[6].(**int)) = item.LatencyMS
	*(dest[7].(**float64)) = item.EstimatedCostUSD
	*(dest[8].(*[]byte)) = gradersRaw
	*(dest[9].(*string)) = item.ErrorMessage
	*(dest[10].(*time.Time)) = item.CreatedAt
	if r.withInput {
		*(dest[11].(*string)) = item.Input
	}
	return nil
}

func (f *fakeEvalQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	runID, _ := args[0].(string)
	withInput := strings.Contains(sql, "eval_dataset_items")
	return &fakeResultRows{items: f.results[runID], withInput: withInput}, nil
}

func (f *fakeEvalQueryer) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestDiffAndExportHandlersAuthorization(t *testing.T) {
	t.Parallel()
	projectA := ids.New()
	projectB := ids.New()
	runA := EvalRun{
		ID: ids.New(), ProjectID: projectA, DatasetID: ids.New(), PromptID: ids.New(), RevisionID: ids.New(),
		RouteSlug: "support", Status: "completed", TotalItems: 1, PassedItems: 1,
		Graders: []GraderConfig{{Name: "exact", Type: GraderExactMatch}},
	}
	runB := EvalRun{
		ID: ids.New(), ProjectID: projectB, DatasetID: ids.New(), PromptID: ids.New(), RevisionID: ids.New(),
		RouteSlug: "support", Status: "completed", TotalItems: 1, PassedItems: 0,
		Graders: []GraderConfig{{Name: "exact", Type: GraderExactMatch}},
	}
	itemID := ids.New()
	q := &fakeEvalQueryer{
		runs: map[string]EvalRun{runA.ID: runA, runB.ID: runB},
		results: map[string][]EvalRunResultWithInput{
			runA.ID: {{
				EvalRunResult: EvalRunResult{
					ID: ids.New(), RunID: runA.ID, ItemID: itemID, Status: "passed",
					OutputText: "yes", ExpectedOutput: "yes", LatencyMS: intPtr(50),
					GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: true, Score: 1}},
					CreatedAt:     time.Now().UTC(),
				},
				Input: "Is it ok?",
			}},
			runB.ID: {{
				EvalRunResult: EvalRunResult{
					ID: ids.New(), RunID: runB.ID, ItemID: itemID, Status: "failed",
					OutputText: "no", ExpectedOutput: "yes", LatencyMS: intPtr(80),
					GraderResults: []GraderResult{{Name: "exact", Type: GraderExactMatch, Passed: false, Score: 0}},
					CreatedAt:     time.Now().UTC(),
				},
				Input: "Is it ok?",
			}},
		},
	}

	viewerA := authz.Principal{Projects: map[string]string{projectA: "viewer"}}
	viewerBoth := authz.Principal{Projects: map[string]string{projectA: "viewer", projectB: "viewer"}}

	t.Run("diff denies when caller lacks access to compare_to run", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runA.ID+"/diff?compare_to="+runB.ID, nil)
		req.SetPathValue("run_id", runA.ID)
		_, err := diffRunsWithQueryer(req, q, viewerA)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || (prob.Status != http.StatusNotFound && prob.Status != http.StatusForbidden) {
			t.Fatalf("got err %v, want 403 or 404 problem", err)
		}
	})

	t.Run("diff denies when caller lacks access to baseline run", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runB.ID+"/diff?compare_to="+runA.ID, nil)
		req.SetPathValue("run_id", runB.ID)
		_, err := diffRunsWithQueryer(req, q, viewerA)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || (prob.Status != http.StatusNotFound && prob.Status != http.StatusForbidden) {
			t.Fatalf("got err %v, want 403 or 404 problem", err)
		}
	})

	t.Run("diff succeeds when caller has View on both runs", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runA.ID+"/diff?compare_to="+runB.ID, nil)
		req.SetPathValue("run_id", runA.ID)
		reply, err := diffRunsWithQueryer(req, q, viewerBoth)
		if err != nil {
			t.Fatalf("diffRunsWithQueryer error: %v", err)
		}
		diff, ok := reply.Body.(EvalRunDiff)
		if !ok {
			t.Fatalf("reply.Body type = %T, want EvalRunDiff", reply.Body)
		}
		if diff.Summary.Regressed != 1 || len(diff.Items) != 1 {
			t.Fatalf("unexpected diff: %+v", diff)
		}
	})

	t.Run("diff rejects missing compare_to", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runA.ID+"/diff", nil)
		req.SetPathValue("run_id", runA.ID)
		_, err := diffRunsWithQueryer(req, q, viewerBoth)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "compare_to" {
			t.Fatalf("got err %v, want 422 problem on compare_to", err)
		}
	})

	t.Run("export CSV enforces authorization and sets attachment headers", func(t *testing.T) {
		t.Parallel()
		unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runB.ID+"/export.csv", nil)
		unauthReq.SetPathValue("run_id", runB.ID)
		rec := httptest.NewRecorder()
		err := exportRunCSVWithQueryer(rec, unauthReq, q, viewerA)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || (prob.Status != http.StatusNotFound && prob.Status != http.StatusForbidden) {
			t.Fatalf("got err %v, want 403 or 404 problem", err)
		}

		authReq := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runA.ID+"/export.csv", nil)
		authReq.SetPathValue("run_id", runA.ID)
		rec = httptest.NewRecorder()
		if err := exportRunCSVWithQueryer(rec, authReq, q, viewerA); err != nil {
			t.Fatalf("exportRunCSVWithQueryer error: %v", err)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
			t.Fatalf("Content-Type = %q", ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, runA.ID+".csv") {
			t.Fatalf("Content-Disposition = %q", cd)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		if !strings.Contains(rec.Body.String(), "grader:exact:passed") {
			t.Fatalf("missing dynamic grader column in CSV: %s", rec.Body.String())
		}
	})

	t.Run("export JSONL enforces authorization and sets attachment headers", func(t *testing.T) {
		t.Parallel()
		unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runB.ID+"/export.jsonl", nil)
		unauthReq.SetPathValue("run_id", runB.ID)
		rec := httptest.NewRecorder()
		err := exportRunJSONLWithQueryer(rec, unauthReq, q, viewerA)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || (prob.Status != http.StatusNotFound && prob.Status != http.StatusForbidden) {
			t.Fatalf("got err %v, want 403 or 404 problem", err)
		}

		authReq := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs/"+runA.ID+"/export.jsonl", nil)
		authReq.SetPathValue("run_id", runA.ID)
		rec = httptest.NewRecorder()
		if err := exportRunJSONLWithQueryer(rec, authReq, q, viewerA); err != nil {
			t.Fatalf("exportRunJSONLWithQueryer error: %v", err)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson; charset=utf-8" {
			t.Fatalf("Content-Type = %q", ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, runA.ID+".jsonl") {
			t.Fatalf("Content-Disposition = %q", cd)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		var decoded EvalRunResult
		if err := json.Unmarshal([]byte(strings.TrimSpace(rec.Body.String())), &decoded); err != nil {
			t.Fatalf("invalid JSONL output: %v", err)
		}
		if decoded.ItemID != itemID || decoded.Status != "passed" {
			t.Fatalf("unexpected JSONL row: %+v", decoded)
		}
	})
}
