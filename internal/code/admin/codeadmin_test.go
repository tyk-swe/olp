package admin_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/admin"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestCodeConfigurationWritesRequireProjectManagement(t *testing.T) {
	const project = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	principal := authz.Principal{Projects: map[string]string{project: "developer"}}
	for name, save := range map[string]func() error{
		"pool": func() error {
			_, err := admin.SavePool(t.Context(), nil, principal, project, project, admin.PoolInput{ProjectID: strings.ToUpper(project), Name: "personal work", Kind: "shared", AccountIDs: []string{}, APIKeyIDs: []string{}}, false)
			return err
		},
		"budget": func() error {
			_, err := admin.SaveBudget(t.Context(), nil, principal, project, project, admin.BudgetInput{ProjectID: strings.ToUpper(project), DailyTokens: new(int64(100)), Enabled: true}, false)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			var problem *problem.Problem
			if err := save(); !errors.As(err, &problem) || problem.Status != 403 {
				t.Fatalf("project member changed coding policy, got %v", err)
			}
		})
	}
}

func TestCodeConfigurationPoolNormalizesAssignments(t *testing.T) {
	const id = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	input, err := (admin.PoolInput{ProjectID: strings.ToUpper(id), Name: "pool", Kind: "personal", OwnerUserID: new(strings.ToUpper(id)), AccountIDs: []string{strings.ToUpper(id)}, AccountWeights: map[string]int64{id: 3}, APIKeyIDs: []string{strings.ToUpper(id)}}).Validated()
	if err != nil {
		t.Fatal(err)
	}
	if input.ProjectID != id || *input.OwnerUserID != id || input.AccountIDs[0] != id || input.APIKeyIDs[0] != id || input.AccountWeights[id] != 3 {
		t.Fatalf("validated pool changed UUID assignment semantics %+v", input)
	}
}

func TestCodeConfigurationAliasesUseRequestModelNames(t *testing.T) {
	t.Parallel()
	const id = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	for _, alias := range []string{"team/fast", "team+fast", "team=fast"} {
		input := admin.CodeRouteInput{
			ProjectID: id, PoolID: id, Slug: "coding", Models: []string{"native"},
			ModelRewriting: true, Aliases: map[string]string{alias: "native"},
		}
		err := input.Validate()
		if (err == nil) != (code.ValidateModels([]string{alias}) == nil) {
			t.Errorf("alias %q has different validity in a route and a request, route error = %v", alias, err)
		}
	}
}

func TestCodeConfigurationPoolValidatesOwnershipAndWeights(t *testing.T) {
	const id = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	for _, test := range []struct {
		kind  string
		owner *string
		valid bool
	}{
		{"shared", nil, true},
		{"personal", new(id), true},
		{"shared", new(id), false},
		{"personal", nil, false},
		{"unknown", nil, false},
	} {
		t.Run(fmt.Sprintf("%s/owner-%t", test.kind, test.owner != nil), func(t *testing.T) {
			input := admin.PoolInput{ProjectID: id, Name: "pool", Kind: test.kind, OwnerUserID: test.owner, AccountIDs: []string{}, APIKeyIDs: []string{}}
			if err := input.Validate(); (err == nil) != test.valid {
				t.Fatalf("pool ownership validity %t, error %v", test.valid, err)
			}
		})
	}
	for _, test := range []struct {
		weight int64
		valid  bool
	}{{0, false}, {1, true}, {2147483647, true}, {2147483648, false}} {
		t.Run(fmt.Sprintf("weight-%d", test.weight), func(t *testing.T) {
			input := admin.PoolInput{ProjectID: id, Name: "pool", Kind: "shared", AccountIDs: []string{id}, APIKeyIDs: []string{}, AccountWeights: map[string]int64{id: test.weight}}
			validated, err := input.Validated()
			if (err == nil) != test.valid || test.valid && validated.AccountWeights[id] != test.weight {
				t.Fatalf("pool weight validity %t or value changed, got %+v, error %v", test.valid, validated, err)
			}
		})
	}
}

func TestCodeConfigurationBudgetRequiresPositiveSafeTokenCaps(t *testing.T) {
	const id = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	if err := (admin.BudgetInput{ProjectID: id}).Validate(); err == nil {
		t.Fatal("budget without a token cap accepted")
	}
	for _, test := range []struct {
		tokens int64
		valid  bool
	}{{-1, false}, {0, false}, {1, true}, {1<<53 - 1, true}, {1 << 53, false}} {
		for _, daily := range []bool{false, true} {
			t.Run(fmt.Sprintf("tokens-%d/daily-%t", test.tokens, daily), func(t *testing.T) {
				input := func() admin.BudgetInput {
					if daily {
						return admin.BudgetInput{ProjectID: id, DailyTokens: new(test.tokens)}
					}
					return admin.BudgetInput{ProjectID: id, MonthlyTokens: new(test.tokens)}
				}()
				validated, err := input.Validated()
				if (err == nil) != test.valid {
					t.Fatalf("token cap validity %t, error %v", test.valid, err)
				}
				if test.valid && (daily && (validated.DailyTokens == nil || *validated.DailyTokens != test.tokens) || !daily && (validated.MonthlyTokens == nil || *validated.MonthlyTokens != test.tokens)) {
					t.Fatalf("token cap changed during validation %+v", validated)
				}
			})
		}
	}
}

func TestListUsesPrincipalProjectFilter(t *testing.T) {
	const allowed = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	const other = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
	principal := authz.Principal{Projects: map[string]string{allowed: "developer"}}

	cases := []struct {
		name      string
		projectID string
		status    int
		field     string
	}{
		{"invalid uuid", "not-a-uuid", http.StatusUnprocessableEntity, "project_id"},
		{"uppercase out-of-scope project", strings.ToUpper(other), http.StatusNotFound, ""},
		{"out-of-scope project", other, http.StatusNotFound, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/code-accounts?project_id="+tc.projectID, nil)
			_, err := admin.List(nil, req, principal, func(item struct{ ID string }) string { return item.ID }, "SELECT 1")
			var p *problem.Problem
			if !errors.As(err, &p) || p.Status != tc.status || p.Field != tc.field {
				t.Fatalf("got error %v, want status=%d field=%q", err, tc.status, tc.field)
			}
		})
	}
}

func TestListRefusesAMalformedOrOversizedIDList(t *testing.T) {
	const id = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	match := admin.Match{Field: "attempt_ids", SQL: `x.attempt_id=ANY($%[1]d::uuid[])`, Many: true}
	for name, value := range map[string]string{
		"empty entry": id + ",",
		"not a uuid":  id + ",attempt",
		"too many":    strings.Repeat(id+",", 100) + id,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/code/decisions?attempt_ids="+url.QueryEscape(value), nil)
			_, err := admin.List(nil, req, authz.Principal{AllProjects: true}, func(item struct{ ID string }) string { return item.ID }, "SELECT 1", match)
			var p *problem.Problem
			if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity || p.Field != match.Field {
				t.Fatalf("got error %v, want a refusal of %s", err, match.Field)
			}
		})
	}
}

func TestCodeRouteNormalizesPaidRunnerID(t *testing.T) {
	const runner = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	route, err := (admin.CodeRouteInput{
		ProjectID: runner, PoolID: runner, Slug: "paid", Models: []string{"model"}, PaidParticipation: true,
		PaidTargets: map[string]code.PaidTarget{"model": {
			ProviderID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602", SlotID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603", RunnerID: strings.ToUpper(runner),
		}},
	}).Validated()
	if err != nil || route.PaidTargets["model"].RunnerID != runner {
		t.Fatalf("paid targets %v, error %v", route.PaidTargets, err)
	}
}
