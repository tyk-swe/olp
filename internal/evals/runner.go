package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

const (
	maxConcurrentRuns  = 4
	maxItemConcurrency = 4
	itemTimeout        = 90 * time.Second
)

type ExecutionInput struct {
	ProjectID  string
	UserID     string
	RouteSlug  string
	PromptID   string
	RevisionID string
	Definition *prompts.Definition
	Variables  map[string]json.RawMessage
	ExtraInput string
}

type ExecutionOutput struct {
	Text             string
	LatencyMS        int
	EstimatedCostUSD float64
}

// Executor runs a single prompt or text evaluation request through a route.
type Executor interface {
	ExecutePrompt(ctx context.Context, in ExecutionInput) (ExecutionOutput, error)
	ExecuteText(ctx context.Context, projectID, userID, routeSlug, systemPrompt, userPrompt string) (ExecutionOutput, error)
}

// GatewayExecutor executes evaluation items through OLP's MemberGeneration path,
// enforcing route admission policies and recording usage telemetry.
type GatewayExecutor struct {
	Generate func(*http.Request, kernel.Member) *kernel.MemberGeneration
}

func (g GatewayExecutor) ExecutePrompt(ctx context.Context, in ExecutionInput) (ExecutionOutput, error) {
	if g.Generate == nil {
		return ExecutionOutput{}, errors.New("gateway executor is unavailable")
	}
	if in.Definition == nil {
		return ExecutionOutput{}, errors.New("prompt definition is missing")
	}
	rendered, err := in.Definition.RenderJSONMessages(in.Variables, prompts.MaxTemplateBytes)
	if err != nil {
		return ExecutionOutput{}, fmt.Errorf("render prompt variables: %w", err)
	}
	msgs := make([]map[string]any, 0, len(rendered)+1)
	for _, m := range rendered {
		msgs = append(msgs, map[string]any{"role": m.Role, "content": m.Content})
	}
	if strings.TrimSpace(in.ExtraInput) != "" {
		msgs = append(msgs, map[string]any{"role": "user", "content": in.ExtraInput})
	}
	payload := map[string]any{
		"model":    in.RouteSlug,
		"messages": msgs,
	}
	if p := in.Definition.DefaultParameters; p != nil {
		if p.Temperature != nil {
			payload["temperature"] = *p.Temperature
		}
		if p.TopP != nil {
			payload["top_p"] = *p.TopP
		}
		if p.MaxOutputTokens != nil {
			payload["max_tokens"] = *p.MaxOutputTokens
		}
	}
	ref := &usage.PromptReference{ID: in.PromptID, RevisionID: in.RevisionID}
	return g.executeChat(ctx, in.ProjectID, in.UserID, payload, ref)
}

func (g GatewayExecutor) ExecuteText(ctx context.Context, projectID, userID, routeSlug, systemPrompt, userPrompt string) (ExecutionOutput, error) {
	if g.Generate == nil {
		return ExecutionOutput{}, errors.New("gateway executor is unavailable")
	}
	msgs := []map[string]any{}
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": systemPrompt})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": userPrompt})
	payload := map[string]any{
		"model":    routeSlug,
		"messages": msgs,
	}
	return g.executeChat(ctx, projectID, userID, payload, nil)
}

func (g GatewayExecutor) executeChat(ctx context.Context, projectID, userID string, payload map[string]any, ref *usage.PromptReference) (ExecutionOutput, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return ExecutionOutput{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	if err != nil {
		return ExecutionOutput{}, err
	}
	member := kernel.Member{
		UserID:   userID,
		Document: body,
		Admit:    evaluationRoute(projectID),
	}
	gen := g.Generate(req, member)
	parsed, err := protocols.Parse(wire.Chat, body, "")
	if err != nil {
		return ExecutionOutput{}, err
	}
	out, trail := gen.Run(ctx, kernel.ParsedRequest{
		Request:   parsed,
		Reference: ref,
		Decoded:   int64(len(body)),
	}, nil)
	if out.Err != nil {
		return ExecutionOutput{}, fmt.Errorf("%s: %s", out.Err.Code, out.Err.Message)
	}
	var text string
	if out.Completion != nil {
		text = out.Completion.OutputText
	}
	cost := estimateTrailCost(trail, out.Completion)
	return ExecutionOutput{
		Text:             text,
		LatencyMS:        int(trail.Elapsed.Milliseconds()),
		EstimatedCostUSD: cost,
	}, nil
}

func evaluationRoute(projectID string) func(*routing.Route) *fault.Error {
	return func(route *routing.Route) *fault.Error {
		if route.ProjectID == nil || *route.ProjectID != projectID {
			return fault.ModelNotFound(route.Slug)
		}
		return nil
	}
}

func estimateTrailCost(trail kernel.MemberTrail, c *wire.Completion) float64 {
	var fact *events.AttemptFact
	for i := len(trail.Facts) - 1; i >= 0; i-- {
		if events.AttemptSuccessful(&trail.Facts[i]) {
			fact = &trail.Facts[i]
			break
		}
	}
	if fact == nil && len(trail.Facts) > 0 {
		fact = &trail.Facts[len(trail.Facts)-1]
	}
	if fact == nil || fact.Price == nil {
		return 0
	}
	var attemptUsage usage.AttemptUsage
	if c != nil && c.Usage != nil {
		attemptUsage = usage.ObservedAttemptUsage(c.Usage, true, "generation")
	} else {
		attemptUsage = events.AttemptUsage(fact, "generation")
	}
	successful := events.AttemptSuccessful(fact) || fact.Class == kernel.ClassSuccess || (fact.Class == "" && fact.Status == 0)
	cost, ok := fact.Price.Cost(attemptUsage, fact.StartedAt, successful, fact.Discount)
	if !ok {
		return 0
	}
	parsed, err := strconv.ParseFloat(cost.String(), 64)
	if err != nil {
		return 0
	}
	return parsed
}

// RunStore persists evaluation run progress and per-item results.
type RunStore interface {
	InsertResult(ctx context.Context, res EvalRunResult) error
	// UpdateProgress returns the stored status, which is "cancelled" once any
	// replica has cancelled the run.
	UpdateProgress(ctx context.Context, run EvalRun) (string, error)
}

type pgRunStore struct {
	pool *pgxpool.Pool
}

func (s pgRunStore) InsertResult(ctx context.Context, res EvalRunResult) error {
	return InsertEvalRunResult(ctx, s.pool, res)
}

func (s pgRunStore) UpdateProgress(ctx context.Context, run EvalRun) (string, error) {
	return UpdateEvalRunProgress(ctx, s.pool, run)
}

// Runner executes evaluation runs in bounded background goroutines.
type Runner struct {
	executor Executor
	store    RunStore
	log      *slog.Logger
	runSem   chan struct{}

	mu     sync.Mutex
	active map[string]context.CancelFunc
}

func NewRunner(executor Executor, store RunStore, log *slog.Logger) *Runner {
	if log == nil {
		log = slog.Default()
	}
	return &Runner{
		executor: executor,
		store:    store,
		log:      log,
		runSem:   make(chan struct{}, maxConcurrentRuns),
		active:   make(map[string]context.CancelFunc),
	}
}

func (r *Runner) Start(run EvalRun, userID string, revision agent.Revision, items []DatasetItem) {
	ctx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	r.active[run.ID] = cancel
	r.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			delete(r.active, run.ID)
			r.mu.Unlock()
		}()
		select {
		case r.runSem <- struct{}{}:
			defer func() { <-r.runSem }()
		case <-ctx.Done():
			now := time.Now().UTC()
			run.Status = "cancelled"
			run.CompletedAt = &now
			_, _ = r.store.UpdateProgress(context.Background(), run)
			return
		}
		r.ExecuteRun(ctx, run, userID, revision, items)
	}()
}

func (r *Runner) Cancel(runID string) bool {
	r.mu.Lock()
	cancel, ok := r.active[runID]
	r.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// ExecuteRun executes all items for a single evaluation run synchronously,
// enforcing max_items, max_cost_usd, and cancellation, whether it arrives
// through the context or is found in the store between items.
func (r *Runner) ExecuteRun(ctx context.Context, run EvalRun, userID string, revision agent.Revision, items []DatasetItem) EvalRun {
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	save := func(snapshot EvalRun) (string, error) {
		status, err := r.store.UpdateProgress(context.Background(), snapshot)
		if status == "cancelled" {
			cancelRun()
		}
		return status, err
	}
	if len(items) > run.MaxItems {
		items = items[:run.MaxItems]
	}
	started := time.Now().UTC()
	run.Status = "running"
	run.TotalItems = len(items)
	run.StartedAt = &started
	if _, err := save(run); err != nil {
		r.log.Warn("Failed to mark eval run running", "run_id", run.ID, "error", err)
	}

	var (
		mu             sync.Mutex
		totalLatencyMS int64
		latencyCount   int64
		costExceeded   bool
	)

	// A request's price is known only when it finishes. A capped run must
	// account for it before admitting another prompt or rubric request.
	concurrency := maxItemConcurrency
	if run.MaxCostUSD != nil {
		concurrency = 1
	}
	graders := compileGraders(run.Graders)
	itemSem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	for _, item := range items {
		itemSem <- struct{}{}
		if ctx.Err() != nil {
			<-itemSem
			break
		}
		mu.Lock()
		spent := run.EstimatedCostUSD
		exceeded := run.MaxCostUSD != nil && spent >= *run.MaxCostUSD
		if exceeded {
			costExceeded = true
		}
		mu.Unlock()

		if exceeded {
			<-itemSem
			skipped := EvalRunResult{
				ID:             ids.New(),
				RunID:          run.ID,
				ItemID:         item.ID,
				Status:         "skipped",
				ExpectedOutput: item.ExpectedOutput,
				GraderResults:  []GraderResult{},
				ErrorMessage:   "Per-run cost bound exceeded.",
				CreatedAt:      time.Now().UTC(),
			}
			_ = r.store.InsertResult(context.Background(), skipped)
			mu.Lock()
			run.CompletedItems++
			mu.Unlock()
			continue
		}

		wg.Add(1)
		go func(it DatasetItem) {
			defer wg.Done()
			defer func() { <-itemSem }()

			itemCtx, cancel := context.WithTimeout(ctx, itemTimeout)
			defer cancel()

			out, execErr := r.executor.ExecutePrompt(itemCtx, ExecutionInput{
				ProjectID:  run.ProjectID,
				UserID:     userID,
				RouteSlug:  run.RouteSlug,
				PromptID:   run.PromptID,
				RevisionID: run.RevisionID,
				Definition: revision.Definition.Prompt,
				Variables:  it.Variables,
				ExtraInput: it.Input,
			})

			res := EvalRunResult{
				ID:             ids.New(),
				RunID:          run.ID,
				ItemID:         it.ID,
				ExpectedOutput: it.ExpectedOutput,
				GraderResults:  []GraderResult{},
				CreatedAt:      time.Now().UTC(),
			}

			if execErr != nil {
				res.Status = "error"
				res.ErrorMessage = execErr.Error()
			} else {
				res.OutputText = out.Text
				lat := out.LatencyMS
				res.LatencyMS = &lat
				cost := out.EstimatedCostUSD
				stopped := false
				judge := func(jCtx context.Context, routeSlug, systemPrompt, userPrompt string) (string, error) {
					if run.MaxCostUSD != nil && spent+cost >= *run.MaxCostUSD {
						stopped = true
						return "", errors.New("per-run cost bound reached")
					}
					// Another replica's cancel reaches this run only through the store.
					mu.Lock()
					progress := run
					mu.Unlock()
					_, _ = save(progress)
					if err := jCtx.Err(); err != nil {
						return "", err
					}
					verdict, err := r.executor.ExecuteText(jCtx, run.ProjectID, userID, routeSlug, systemPrompt, userPrompt)
					cost += verdict.EstimatedCostUSD
					return verdict.Text, err
				}
				graderResults, passed := graders.evaluate(itemCtx, run.RouteSlug, it.Input, out.Text, it.ExpectedOutput, judge)
				res.EstimatedCostUSD = &cost
				res.GraderResults = graderResults
				if stopped {
					res.Status = "skipped"
					res.ErrorMessage = "Per-run cost bound reached before rubric grading completed."
				} else if passed {
					res.Status = "passed"
				} else {
					res.Status = "failed"
				}
			}

			if err := r.store.InsertResult(context.Background(), res); err != nil {
				r.log.Warn("Failed to persist eval run item result", "run_id", run.ID, "item_id", it.ID, "error", err)
			}

			mu.Lock()
			run.CompletedItems++
			switch res.Status {
			case "passed":
				run.PassedItems++
			case "failed":
				run.FailedItems++
			case "error":
				run.ErrorItems++
			}
			if res.LatencyMS != nil {
				totalLatencyMS += int64(*res.LatencyMS)
				latencyCount++
				mean := float64(totalLatencyMS) / float64(latencyCount)
				run.MeanLatencyMS = &mean
			}
			if res.EstimatedCostUSD != nil {
				run.EstimatedCostUSD += *res.EstimatedCostUSD
			}
			if res.Status == "skipped" {
				costExceeded = true
			}
			snapshot := run
			mu.Unlock()

			_, _ = save(snapshot)
		}(item)
	}

	wg.Wait()

	completed := time.Now().UTC()
	run.CompletedAt = &completed
	if ctx.Err() != nil {
		run.Status = "cancelled"
	} else {
		run.Status = "completed"
		if costExceeded {
			run.ErrorMessage = "Run stopped early after reaching max_cost_usd bound."
		}
	}
	if status, err := save(run); err != nil {
		r.log.Warn("Failed to finalize eval run", "run_id", run.ID, "error", err)
	} else {
		run.Status = status
	}
	return run
}
