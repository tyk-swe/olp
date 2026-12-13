package simulate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	maxFixtureFileBytes = 256 << 10
	maxFixtures         = 16
)

var fixtureName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_. -]{0,63}$`)

type fixtureFile struct {
	Synthetic bool           `json:"synthetic"`
	Fixtures  []routeFixture `json:"fixtures"`
}

type routeFixture struct {
	Name             string            `json:"name"`
	Operation        string            `json:"operation"`
	Surface          string            `json:"surface"`
	Mode             string            `json:"mode"`
	Dialect          string            `json:"dialect"`
	Seed             string            `json:"seed"`
	Request          json.RawMessage   `json:"request"`
	Attribution      map[string]string `json:"attribution"`
	ClassifierLabels map[string]string `json:"classifier_labels"`
	ExpectEligible   *bool             `json:"expect_eligible"`
}

func (f routeFixture) input() simulationInput {
	return simulationInput{
		Operation: f.Operation, Request: f.Request,
		simulationOptions: simulationOptions{
			Surface: f.Surface, Mode: f.Mode, Dialect: f.Dialect,
			Seed: f.Seed, Attribution: f.Attribution, ClassifierLabels: f.ClassifierLabels,
		},
	}
}

func (f fixtureFile) validate() error {
	if !f.Synthetic {
		return problem.Invalid("synthetic", "Confirm the file uses only synthetic requests and labels.")
	}
	if len(f.Fixtures) < 1 || len(f.Fixtures) > maxFixtures {
		return problem.Invalid("fixtures", "Use between 1 and 16 fixtures.")
	}
	seen := make(map[string]bool, len(f.Fixtures))
	for i, item := range f.Fixtures {
		field := fmt.Sprintf("fixtures.%d", i)
		if !fixtureName.MatchString(item.Name) || seen[item.Name] {
			return problem.Invalid(field+".name", "Use a distinct name of 1 to 64 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit.")
		}
		seen[item.Name] = true
		if len(item.Seed) == 0 || len(item.Seed) > 256 {
			return problem.Invalid(field+".seed", "Use a seed of 1 to 256 bytes.")
		}
		if err := validTuple(item.Operation, item.Surface, item.Mode); err != nil {
			return problem.Invalid(field, "Choose a supported operation, surface and mode.")
		}
		if !bytes.HasPrefix(bytes.TrimSpace(item.Request), []byte("{")) {
			return problem.Invalid(field+".request", "Provide a synthetic native request object.")
		}
		if err := validSimulationLabels(item.input()); err != nil {
			return problem.Invalid(field, "Use at most 16 attribution labels and 16 classifier labels, with names of 1 to 64 bytes and values of at most 256 bytes.")
		}
	}
	return nil
}

type fixtureReport struct {
	PublishedRevisionID string          `json:"published_revision_id"`
	PublishedRevision   int             `json:"published_revision"`
	DraftETag           string          `json:"draft_etag"`
	PlanningTime        time.Time       `json:"planning_time"`
	LiveSupply          string          `json:"live_supply"`
	Passed              bool            `json:"passed"`
	Results             []fixtureResult `json:"results"`
}

func (s *Server) checkFixtures(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var file fixtureFile
	if err := httpkit.DecodeUnique(r, &file); err != nil {
		return httpkit.Reply{}, err
	}
	if err := file.validate(); err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.access.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	d, err := routes.ReadDraftPlan(ctx, tx, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(d.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	snapshot, err := release.ReadSnapshot(ctx, tx)
	if err != nil {
		return httpkit.Reply{}, err
	}
	published, ok := snapshot.Routes[d.Slug]
	if !ok || !routes.SameProject(d.ProjectID, published.ProjectID) {
		return httpkit.Reply{}, problem.Fail(409, "no_published_fixture_baseline", "Publish a revision for this route in the draft's project before checking fixtures.")
	}
	if err := d.ValidateFidelity(); err != nil {
		return httpkit.Reply{}, err
	}
	draftRoute, err := d.PlanningRoute(ctx, tx, published.ID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	withDraft := *snapshot
	withDraft.Routes = maps.Clone(snapshot.Routes)
	withDraft.Routes[d.Slug] = draftRoute
	shared, err := s.fixtureSimulation(r, tx, p, published)
	if err != nil {
		return httpkit.Reply{}, err
	}
	results, err := s.compareFixtures(shared, snapshot, &withDraft, d.Slug, file.Fixtures)
	if err != nil {
		return httpkit.Reply{}, err
	}
	passed := !slices.ContainsFunc(results, func(result fixtureResult) bool { return !result.Passed })
	return httpkit.OK(fixtureReport{
		PublishedRevisionID: published.RevisionID, PublishedRevision: published.Revision, DraftETag: d.ETag,
		PlanningTime: shared.now, LiveSupply: "not_simulated", Passed: passed, Results: results,
	}), nil
}

func (s *Server) fixtureSimulation(r *http.Request, tx pgx.Tx, p authz.Principal, named routing.Route) (*simulationState, error) {
	authority, err := s.inspectionKey(r, tx, p, nil, named)
	if err != nil {
		return nil, err
	}
	inputs, err := s.routingInputs(r, tx)
	if err != nil {
		return nil, err
	}
	ineligible, err := release.ReadIneligible(r.Context(), tx, nil)
	if err != nil {
		return nil, err
	}
	return &simulationState{
		ctx: r.Context(), inputs: inputs, now: time.Now().UTC(), authority: authority,
		loadEligibility: func(routing.Route) (func(string) routing.Eligibility, error) {
			return func(id string) routing.Eligibility { return ineligible[id] }, nil
		},
	}, nil
}

func (s *Server) compareFixtures(shared *simulationState, published, draft *routing.Snapshot, slug string, fixtures []routeFixture) ([]fixtureResult, error) {
	results := make([]fixtureResult, 0, len(fixtures))
	for i, fixture := range fixtures {
		baseline, err := s.fixturePlan(shared, published, fixture.input(), slug)
		if err != nil {
			return nil, fixturePlanError(i, err)
		}
		proposed, err := s.fixturePlan(shared, draft, fixture.input(), slug)
		if err != nil {
			return nil, fixturePlanError(i, err)
		}
		results = append(results, fixtureResult{
			Name: fixture.Name, Published: baseline, Draft: proposed,
			Changes: diffFixturePlans(baseline, proposed), ExpectEligible: fixture.ExpectEligible,
			Passed: fixture.ExpectEligible == nil || *fixture.ExpectEligible == (proposed.Winner != nil),
		})
	}
	return results, nil
}

func fixturePlanError(index int, err error) error {
	var refusal *problem.Problem
	if errors.As(err, &refusal) && refusal.Status == http.StatusUnprocessableEntity {
		return problem.Invalid(fmt.Sprintf("fixtures.%d", index), "The request could not be inspected for both revisions. Check its route, dialect and delivery mode.")
	}
	return err
}
