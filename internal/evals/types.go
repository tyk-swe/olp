package evals

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

const (
	DefaultMaxItems = 100
	HardMaxItems    = 500
	MaxGraders      = 16
)

type Dataset struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ETag        string    `json:"etag"`
	ItemCount   int       `json:"item_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type DatasetWrite struct {
	ProjectID   string `json:"project_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func (d DatasetWrite) Validate() error {
	if !ids.Valid(d.ProjectID) {
		return fmt.Errorf("project_id: choose an owning project")
	}
	name := strings.TrimSpace(d.Name)
	if len(name) == 0 || len(name) > 100 || strings.ContainsAny(name, "\x00\r\n") {
		return fmt.Errorf("name: use 1–100 characters")
	}
	if len(d.Description) > 2000 {
		return fmt.Errorf("description: use at most 2000 characters")
	}
	return nil
}

type DatasetItem struct {
	ID             string                     `json:"id"`
	DatasetID      string                     `json:"dataset_id"`
	Input          string                     `json:"input"`
	Variables      map[string]json.RawMessage `json:"variables"`
	ExpectedOutput string                     `json:"expected_output"`
	Metadata       map[string]any             `json:"metadata"`
	CreatedAt      time.Time                  `json:"created_at"`
	UpdatedAt      time.Time                  `json:"updated_at"`
}

type DatasetItemWrite struct {
	Input          string                     `json:"input,omitempty"`
	Variables      map[string]json.RawMessage `json:"variables,omitempty"`
	ExpectedOutput string                     `json:"expected_output,omitempty"`
	Metadata       map[string]any             `json:"metadata,omitempty"`
}

func (w DatasetItemWrite) Validate() error {
	if len(w.Input) > 65536 {
		return fmt.Errorf("input: exceeds 64 KiB limit")
	}
	if len(w.ExpectedOutput) > 65536 {
		return fmt.Errorf("expected_output: exceeds 64 KiB limit")
	}
	if len(w.Variables) > 0 {
		encoded, err := json.Marshal(w.Variables)
		if err != nil || len(encoded) > 65536 {
			return fmt.Errorf("variables: must be a JSON object up to 64 KiB")
		}
	}
	if len(w.Metadata) > 0 {
		encoded, err := json.Marshal(w.Metadata)
		if err != nil || len(encoded) > 16384 {
			return fmt.Errorf("metadata: must be a JSON object up to 16 KiB")
		}
	}
	return nil
}

type GraderType string

const (
	GraderExactMatch GraderType = "exact_match"
	GraderSubstring  GraderType = "substring"
	GraderRegex      GraderType = "regex"
	GraderJSONSchema GraderType = "json_schema"
	GraderLLMRubric  GraderType = "llm_rubric"
)

type GraderConfig struct {
	Name           string          `json:"name"`
	Type           GraderType      `json:"type"`
	Value          string          `json:"value,omitempty"`
	Pattern        string          `json:"pattern,omitempty"`
	Schema         json.RawMessage `json:"schema,omitempty"`
	Rubric         string          `json:"rubric,omitempty"`
	JudgeRoute     string          `json:"judge_route,omitempty"`
	CaseSensitive  *bool           `json:"case_sensitive,omitempty"`
	TrimWhitespace *bool           `json:"trim_whitespace,omitempty"`
}

func (g GraderConfig) Validate() error {
	if len(strings.TrimSpace(g.Name)) == 0 || len(g.Name) > 80 {
		return fmt.Errorf("grader name must be 1–80 characters")
	}
	switch g.Type {
	case GraderExactMatch, GraderSubstring:
		return nil
	case GraderRegex:
		if g.Pattern != "" {
			if _, err := regexp.Compile(g.Pattern); err != nil {
				return fmt.Errorf("invalid regex pattern for grader %q: %w", g.Name, err)
			}
		}
		return nil
	case GraderJSONSchema:
		if _, err := compileEvalJSONSchema(g.Schema); err != nil {
			return fmt.Errorf("grader %q requires a valid self-contained JSON schema: %w", g.Name, err)
		}
		return nil
	case GraderLLMRubric:
		if strings.TrimSpace(g.Rubric) == "" {
			return fmt.Errorf("grader %q requires rubric instructions", g.Name)
		}
		if len(g.Rubric) > 8192 {
			return fmt.Errorf("grader %q rubric exceeds 8192 characters", g.Name)
		}
		return nil
	default:
		return fmt.Errorf("unsupported grader type %q", g.Type)
	}
}

type GraderResult struct {
	Name   string     `json:"name"`
	Type   GraderType `json:"type"`
	Passed bool       `json:"passed"`
	Score  float64    `json:"score"`
	Reason string     `json:"reason,omitempty"`
}

type EvalRun struct {
	ID               string         `json:"id"`
	ProjectID        string         `json:"project_id"`
	DatasetID        string         `json:"dataset_id"`
	PromptID         string         `json:"prompt_id"`
	RevisionID       string         `json:"revision_id"`
	RouteSlug        string         `json:"route_slug"`
	Graders          []GraderConfig `json:"graders"`
	MaxItems         int            `json:"max_items"`
	MaxCostUSD       *float64       `json:"max_cost_usd,omitempty"`
	Status           string         `json:"status"`
	TotalItems       int            `json:"total_items"`
	CompletedItems   int            `json:"completed_items"`
	PassedItems      int            `json:"passed_items"`
	FailedItems      int            `json:"failed_items"`
	ErrorItems       int            `json:"error_items"`
	EstimatedCostUSD float64        `json:"estimated_cost_usd"`
	MeanLatencyMS    *float64       `json:"mean_latency_ms,omitempty"`
	ErrorMessage     string         `json:"error_message,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
	StartedAt        *time.Time     `json:"started_at,omitempty"`
	CompletedAt      *time.Time     `json:"completed_at,omitempty"`
}

type EvalRunResult struct {
	ID               string         `json:"id"`
	RunID            string         `json:"run_id"`
	ItemID           string         `json:"item_id"`
	Status           string         `json:"status"`
	OutputText       string         `json:"output_text"`
	ExpectedOutput   string         `json:"expected_output"`
	LatencyMS        *int           `json:"latency_ms,omitempty"`
	EstimatedCostUSD *float64       `json:"estimated_cost_usd,omitempty"`
	GraderResults    []GraderResult `json:"grader_results"`
	ErrorMessage     string         `json:"error_message,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
}

type EvalRunDetail struct {
	EvalRun
	Results []EvalRunResult `json:"results"`
}

// EvalRunResultWithInput pairs a persisted run result with the current dataset
// item input text (when the dataset item still exists).
type EvalRunResultWithInput struct {
	EvalRunResult
	Input string `json:"input"`
}

const (
	DiffStatusAll       = "all"
	DiffStatusChanged   = "changed"
	DiffStatusRegressed = "regressed"
	DiffStatusImproved  = "improved"
	DiffStatusUnchanged = "unchanged"

	DiffClassRegressed = "regressed"
	DiffClassImproved  = "improved"
	// DiffClassChanged keeps the pass verdict but differs in status, output,
	// or grader results.
	DiffClassChanged       = "changed"
	DiffClassUnchanged     = "unchanged"
	DiffClassBaselineOnly  = "baseline_only"
	DiffClassCandidateOnly = "candidate_only"
)

type EvalRunDiffSummary struct {
	TotalItems         int      `json:"total_items"`
	SharedItems        int      `json:"shared_items"`
	Regressed          int      `json:"regressed"`
	Improved           int      `json:"improved"`
	Unchanged          int      `json:"unchanged"`
	Changed            int      `json:"changed"`
	BaselineOnly       int      `json:"baseline_only"`
	CandidateOnly      int      `json:"candidate_only"`
	Unmatched          int      `json:"unmatched"`
	BaselinePassRate   *float64 `json:"baseline_pass_rate,omitempty"`
	CandidatePassRate  *float64 `json:"candidate_pass_rate,omitempty"`
	PassRateDelta      *float64 `json:"pass_rate_delta,omitempty"`
	CostDeltaUSD       float64  `json:"cost_delta_usd"`
	MeanLatencyDeltaMS *float64 `json:"mean_latency_delta_ms,omitempty"`
}

type EvalRunDiffGrader struct {
	Name            string     `json:"name"`
	Type            GraderType `json:"type"`
	BaselinePassed  *bool      `json:"baseline_passed,omitempty"`
	CandidatePassed *bool      `json:"candidate_passed,omitempty"`
	BaselineScore   *float64   `json:"baseline_score,omitempty"`
	CandidateScore  *float64   `json:"candidate_score,omitempty"`
	ScoreDelta      *float64   `json:"score_delta,omitempty"`
	BaselineReason  string     `json:"baseline_reason,omitempty"`
	CandidateReason string     `json:"candidate_reason,omitempty"`
}

type EvalRunDiffItem struct {
	ItemID                  string              `json:"item_id"`
	Classification          string              `json:"classification"`
	StatusChanged           bool                `json:"status_changed"`
	OutputChanged           bool                `json:"output_changed"`
	Input                   string              `json:"input"`
	BaselineExpectedOutput  string              `json:"baseline_expected_output,omitempty"`
	CandidateExpectedOutput string              `json:"candidate_expected_output,omitempty"`
	BaselineStatus          string              `json:"baseline_status,omitempty"`
	CandidateStatus         string              `json:"candidate_status,omitempty"`
	BaselineOutput          string              `json:"baseline_output,omitempty"`
	CandidateOutput         string              `json:"candidate_output,omitempty"`
	BaselineError           string              `json:"baseline_error,omitempty"`
	CandidateError          string              `json:"candidate_error,omitempty"`
	BaselineLatencyMS       *int                `json:"baseline_latency_ms,omitempty"`
	CandidateLatencyMS      *int                `json:"candidate_latency_ms,omitempty"`
	LatencyDeltaMS          *int                `json:"latency_delta_ms,omitempty"`
	BaselineCostUSD         *float64            `json:"baseline_cost_usd,omitempty"`
	CandidateCostUSD        *float64            `json:"candidate_cost_usd,omitempty"`
	CostDeltaUSD            *float64            `json:"cost_delta_usd,omitempty"`
	Graders                 []EvalRunDiffGrader `json:"graders"`
}

type EvalRunDiff struct {
	Baseline  EvalRun            `json:"baseline"`
	Candidate EvalRun            `json:"candidate"`
	Summary   EvalRunDiffSummary `json:"summary"`
	Items     []EvalRunDiffItem  `json:"items"`
}

type CreateRunRequest struct {
	DatasetID  string         `json:"dataset_id"`
	PromptID   string         `json:"prompt_id"`
	RevisionID string         `json:"revision_id"`
	RouteSlug  string         `json:"route_slug"`
	Graders    []GraderConfig `json:"graders"`
	MaxItems   int            `json:"max_items,omitempty"`
	MaxCostUSD *float64       `json:"max_cost_usd,omitempty"`
}

func (r *CreateRunRequest) ValidateAndNormalize() error {
	if !ids.Valid(r.DatasetID) {
		return fmt.Errorf("dataset_id: specify a valid dataset UUID")
	}
	if !ids.Valid(r.PromptID) {
		return fmt.Errorf("prompt_id: specify a valid prompt UUID")
	}
	if !ids.Valid(r.RevisionID) {
		return fmt.Errorf("revision_id: specify a valid prompt revision UUID")
	}
	r.RouteSlug = strings.TrimSpace(r.RouteSlug)
	if len(r.RouteSlug) == 0 || len(r.RouteSlug) > 128 {
		return fmt.Errorf("route_slug: specify a valid route slug")
	}
	if r.MaxItems == 0 {
		r.MaxItems = DefaultMaxItems
	}
	if r.MaxItems < 1 || r.MaxItems > HardMaxItems {
		return fmt.Errorf("max_items: must be between 1 and %d", HardMaxItems)
	}
	if r.MaxCostUSD != nil && *r.MaxCostUSD <= 0 {
		return fmt.Errorf("max_cost_usd: must be positive")
	}
	if len(r.Graders) > MaxGraders {
		return fmt.Errorf("graders: configure at most %d graders", MaxGraders)
	}
	if len(r.Graders) == 0 {
		r.Graders = []GraderConfig{{Name: "exact_match", Type: GraderExactMatch}}
	}
	for _, g := range r.Graders {
		if err := g.Validate(); err != nil {
			return err
		}
	}
	return nil
}
