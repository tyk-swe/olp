package budgets

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/release"
)

type budgetGroupInput struct {
	LimitTemplate             *string `json:"limit_template"`
	RequestsPerMinute         *int64  `json:"requests_per_minute"`
	TokensPerMinute           *int64  `json:"tokens_per_minute"`
	MaxConcurrency            *int64  `json:"max_concurrency"`
	Name                      string  `json:"name"`
	ProjectID                 *string `json:"project_id"`
	DailyCostLimit            *string `json:"daily_cost_limit"`
	MonthlyCostLimit          *string `json:"monthly_cost_limit"`
	WeeklyCostLimit           *string `json:"weekly_cost_limit"`
	TotalCostLimit            *string `json:"total_cost_limit"`
	BudgetDuration            *string `json:"budget_duration"`
	CostBasis                 string  `json:"cost_basis,omitempty"`
	EnforcementMode           string  `json:"enforcement_mode,omitempty"`
	ThrottlePercent           *int    `json:"throttle_percent,omitempty"`
	ThrottleRequestsPerMinute *int64  `json:"throttle_requests_per_minute,omitempty"`
	ThrottleTokensPerMinute   *int64  `json:"throttle_tokens_per_minute,omitempty"`
	RolloverOverspend         bool    `json:"rollover_overspend,omitempty"`
	RolloverUnusedCap         *string `json:"rollover_unused_cap,omitempty"`
}

func validateAndNormalizeBudgetGroup(input *budgetGroupInput) error {
	if err := problem.ValidateText("name", input.Name, 100); err != nil {
		return err
	}
	input.Name = strings.TrimSpace(input.Name)
	if err := authority.ValidateTemplateName(input.LimitTemplate); err != nil {
		return err
	}
	normalizedLimits, err := (authority.AdmissionLimits{
		RequestsPerMinute:         input.RequestsPerMinute,
		TokensPerMinute:           input.TokensPerMinute,
		MaxConcurrency:            input.MaxConcurrency,
		DailyCostLimit:            input.DailyCostLimit,
		MonthlyCostLimit:          input.MonthlyCostLimit,
		WeeklyCostLimit:           input.WeeklyCostLimit,
		TotalCostLimit:            input.TotalCostLimit,
		BudgetDuration:            input.BudgetDuration,
		CostBasis:                 input.CostBasis,
		EnforcementMode:           input.EnforcementMode,
		ThrottlePercent:           input.ThrottlePercent,
		ThrottleRequestsPerMinute: input.ThrottleRequestsPerMinute,
		ThrottleTokensPerMinute:   input.ThrottleTokensPerMinute,
		RolloverOverspend:         input.RolloverOverspend,
		RolloverUnusedCap:         input.RolloverUnusedCap,
	}).Normalized()
	if err != nil {
		return err
	}
	input.DailyCostLimit = normalizedLimits.DailyCostLimit
	input.MonthlyCostLimit = normalizedLimits.MonthlyCostLimit
	input.WeeklyCostLimit = normalizedLimits.WeeklyCostLimit
	input.TotalCostLimit = normalizedLimits.TotalCostLimit
	input.BudgetDuration = normalizedLimits.BudgetDuration
	input.ThrottlePercent = normalizedLimits.ThrottlePercent
	input.ThrottleRequestsPerMinute = normalizedLimits.ThrottleRequestsPerMinute
	input.ThrottleTokensPerMinute = normalizedLimits.ThrottleTokensPerMinute
	input.RolloverOverspend = normalizedLimits.RolloverOverspend
	input.RolloverUnusedCap = normalizedLimits.RolloverUnusedCap
	if input.CostBasis == "" {
		input.CostBasis = "cost"
	}
	if input.EnforcementMode == "" {
		input.EnforcementMode = "hard"
	}
	if input.LimitTemplate == nil && input.RequestsPerMinute == nil && input.TokensPerMinute == nil && input.MaxConcurrency == nil && input.DailyCostLimit == nil && input.MonthlyCostLimit == nil && input.WeeklyCostLimit == nil && input.TotalCostLimit == nil {
		return problem.Invalid("daily_cost_limit", "Set at least one limit or reference a template.")
	}
	return nil
}

const budgetGroupFields = `'limit_template',g.limit_template,'requests_per_minute',g.requests_per_minute,'tokens_per_minute',g.tokens_per_minute,'max_concurrency',g.max_concurrency,'effective_limits',g.effective_limits,'id',g.id,'name',g.name,'project_id',g.project_id,'project_name',pr.name,'daily_cost_limit',g.daily_cost_limit::text,'monthly_cost_limit',g.monthly_cost_limit::text,'weekly_cost_limit',g.weekly_cost_limit::text,'total_cost_limit',g.total_cost_limit::text,'budget_duration',g.budget_duration,'cost_basis',g.cost_basis,'enforcement_mode',g.enforcement_mode,'throttle_percent',g.throttle_percent,'throttle_requests_per_minute',g.throttle_requests_per_minute,'throttle_tokens_per_minute',g.throttle_tokens_per_minute,'rollover_overspend',g.rollover_overspend,'rollover_unused_cap',g.rollover_unused_cap::text,'spend_reset_at',g.spend_reset_at,'created_by',g.created_by,'created_by_email',u.email,'etag',g.etag,'created_at',g.created_at,'updated_at',g.updated_at`
const budgetGroupFrom = " FROM olp.budget_groups_with_limits g JOIN olp.users u ON u.id=g.created_by LEFT JOIN olp.projects pr ON pr.id=g.project_id"

func (a *API) groupJSON() string {
	return `jsonb_build_object(` + budgetGroupFields + `,'budget',` + a.groupBudgetSQL() + `)`
}

func (a *API) groupBudgetSQL() string {
	enforcement := "false"
	if a.server.LimitsEnforced() {
		enforcement = "true"
	}
	return `olp.budget_allowances(g.id,g.effective_limits,` + ledger.GroupBudgetSQL("g") +
		`||jsonb_build_object('enforcement_active',` + enforcement + `))`
}

type budgetGroupListItem struct {
	Budget                    json.RawMessage `json:"budget"`
	BudgetDuration            *string         `json:"budget_duration"`
	CostBasis                 string          `json:"cost_basis"`
	CreatedAt                 string          `json:"created_at"`
	CreatedBy                 *string         `json:"created_by"`
	CreatedByEmail            string          `json:"created_by_email"`
	DailyCostLimit            *string         `json:"daily_cost_limit"`
	EffectiveLimits           json.RawMessage `json:"effective_limits"`
	EnforcementMode           string          `json:"enforcement_mode"`
	ETag                      string          `json:"etag"`
	ID                        string          `json:"id"`
	LimitTemplate             *string         `json:"limit_template"`
	MaxConcurrency            *int64          `json:"max_concurrency"`
	MonthlyCostLimit          *string         `json:"monthly_cost_limit"`
	Name                      string          `json:"name"`
	ProjectID                 *string         `json:"project_id"`
	ProjectName               *string         `json:"project_name"`
	RequestsPerMinute         *int64          `json:"requests_per_minute"`
	RolloverOverspend         bool            `json:"rollover_overspend"`
	RolloverUnusedCap         *string         `json:"rollover_unused_cap"`
	SpendResetAt              *string         `json:"spend_reset_at"`
	ThrottlePercent           *int            `json:"throttle_percent"`
	ThrottleRequestsPerMinute *int64          `json:"throttle_requests_per_minute"`
	ThrottleTokensPerMinute   *int64          `json:"throttle_tokens_per_minute"`
	TokensPerMinute           *int64          `json:"tokens_per_minute"`
	TotalCostLimit            *string         `json:"total_cost_limit"`
	UpdatedAt                 string          `json:"updated_at"`
	WeeklyCostLimit           *string         `json:"weekly_cost_limit"`
}

func (a *API) groups(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[budgetGroupListItem](r.Context(), a.server.Pool, `SELECT `+a.groupBudgetSQL()+`,g.budget_duration,g.cost_basis,to_json(g.created_at)#>>'{}',
	g.created_by::text,u.email,g.daily_cost_limit::text,
	g.effective_limits,g.enforcement_mode,g.etag::text,g.id::text,
	g.limit_template,g.max_concurrency,g.monthly_cost_limit::text,
	g.name,g.project_id::text,pr.name,
	g.requests_per_minute,g.rollover_overspend,g.rollover_unused_cap::text,to_json(g.spend_reset_at)#>>'{}',g.throttle_percent,g.throttle_requests_per_minute,g.throttle_tokens_per_minute,g.tokens_per_minute,g.total_cost_limit::text,to_json(g.updated_at)#>>'{}',
	g.weekly_cost_limit::text`+budgetGroupFrom+" WHERE g.id<$1 AND ($2 OR g.project_id=ANY($3::uuid[])) ORDER BY g.id DESC LIMIT $4", page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item budgetGroupListItem) string { return item.ID }), nil
}

func (a *API) group(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "budget_group_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var data []byte
	var etag string
	var projectID *string
	if err = a.server.Pool.QueryRow(r.Context(), "SELECT "+a.groupJSON()+",g.etag::text,g.project_id::text"+budgetGroupFrom+" WHERE g.id=$1", id).Scan(&data, &etag, &projectID); err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(projectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(json.RawMessage(data), etag), nil
}

func (a *API) createGroup(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input budgetGroupInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	projectID, err := ids.ParseProject(input.ProjectID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	input.ProjectID = projectID
	if err := validateAndNormalizeBudgetGroup(&input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.Named("budget_groups", projectID, input.Name), input, func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		return struct{}{}, a.server.RequireProject(r.Context(), tx, p, input.ProjectID)
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if err := projects.CheckLimitTemplates(r.Context(), tx, input.ProjectID, input.LimitTemplate); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		id, etag := ids.New(), ids.New()
		_, err := tx.Exec(r.Context(), "INSERT INTO olp.budget_groups(id,name,project_id,daily_cost_limit,monthly_cost_limit,etag,created_by,limit_template,requests_per_minute,tokens_per_minute,max_concurrency,weekly_cost_limit,total_cost_limit,budget_duration,total_anchor_at,cost_basis,enforcement_mode,throttle_percent,throttle_requests_per_minute,throttle_tokens_per_minute,rollover_overspend,rollover_unused_cap) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,CASE WHEN $13::numeric IS NOT NULL THEN now() ELSE NULL END,$15,$16,$17,$18,$19,$20,$21)", id, input.Name, input.ProjectID, input.DailyCostLimit, input.MonthlyCostLimit, etag, p.UserID(), input.LimitTemplate, input.RequestsPerMinute, input.TokensPerMinute, input.MaxConcurrency, input.WeeklyCostLimit, input.TotalCostLimit, input.BudgetDuration, input.CostBasis, input.EnforcementMode, input.ThrottlePercent, input.ThrottleRequestsPerMinute, input.ThrottleTokensPerMinute, input.RolloverOverspend, input.RolloverUnusedCap)
		reply := httpkit.Reply{Status: 201, ETag: etag, Location: "/api/v1/budget-groups/" + id, Body: map[string]any{"id": id, "etag": etag}}
		return reply, access.Event{Action: "budget_group.create", Resource: "budget_group", ID: id, After: input}, err
	})
}

func (a *API) updateGroup(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var patch map[string]json.RawMessage
	if err := httpkit.Decode(r, &patch); err != nil {
		return httpkit.Reply{}, err
	}
	if patch == nil {
		return httpkit.Reply{}, problem.Invalid("budget_group", "Send a budget group object.")
	}
	allowed := []string{"name", "daily_cost_limit", "monthly_cost_limit", "weekly_cost_limit", "total_cost_limit", "budget_duration", "cost_basis", "enforcement_mode", "throttle_percent", "throttle_requests_per_minute", "throttle_tokens_per_minute", "rollover_overspend", "rollover_unused_cap", "limit_template", "requests_per_minute", "tokens_per_minute", "max_concurrency"}
	for field, value := range patch {
		if !slices.Contains(allowed, field) {
			return httpkit.Reply{}, problem.Invalid(field, "Unknown budget group field.")
		}
		if string(value) == "null" && field == "name" {
			return httpkit.Reply{}, problem.Invalid(field, "This field cannot be null.")
		}
	}
	id, err := httpkit.IDParam(r, "budget_group_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.ProjectRow("budget_groups", id).Authority(), func(tx pgx.Tx, p authz.Principal) (budgetGroupState, error) {
		var etag string
		var current budgetGroupState
		if err := tx.QueryRow(r.Context(), "SELECT etag::text,project_id::text,jsonb_build_object('limit_template',limit_template,'requests_per_minute',requests_per_minute,'tokens_per_minute',tokens_per_minute,'max_concurrency',max_concurrency,'name',name,'daily_cost_limit',daily_cost_limit::text,'monthly_cost_limit',monthly_cost_limit::text,'weekly_cost_limit',weekly_cost_limit::text,'total_cost_limit',total_cost_limit::text,'budget_duration',budget_duration,'cost_basis',cost_basis,'enforcement_mode',enforcement_mode,'throttle_percent',throttle_percent,'throttle_requests_per_minute',throttle_requests_per_minute,'throttle_tokens_per_minute',throttle_tokens_per_minute,'rollover_overspend',rollover_overspend,'rollover_unused_cap',rollover_unused_cap::text),(total_cost_limit IS NOT NULL OR EXISTS (SELECT 1 FROM olp.projects p WHERE p.id=g.project_id AND p.limit_templates->g.limit_template->>'total_cost_limit' IS NOT NULL)) FROM olp.budget_groups g WHERE id=$1 AND retired_at IS NULL FOR UPDATE", id).Scan(&etag, &current.projectID, &current.fields, &current.hadTotal); err != nil {
			return budgetGroupState{}, err
		}
		if err := p.Project(current.projectID, authz.Change); err != nil {
			return budgetGroupState{}, err
		}
		return current, httpkit.Match(r, etag)
	}, func(tx pgx.Tx, _ authz.Principal, current budgetGroupState) (httpkit.Reply, access.Event, error) {
		input, err := current.patched(patch)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := projects.CheckLimitTemplates(r.Context(), tx, current.projectID, input.LimitTemplate); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag := ids.New()
		if _, err := tx.Exec(r.Context(), "UPDATE olp.budget_groups SET name=$1,daily_cost_limit=$2,monthly_cost_limit=$3,etag=$4,updated_at=now(),limit_template=$6,requests_per_minute=$7,tokens_per_minute=$8,max_concurrency=$9,weekly_cost_limit=$10,total_cost_limit=$11,budget_duration=$12,total_anchor_at=CASE WHEN $11::numeric IS NULL AND NOT EXISTS (SELECT 1 FROM olp.projects p WHERE p.id=budget_groups.project_id AND p.limit_templates->$6::text->>'total_cost_limit' IS NOT NULL) THEN NULL WHEN NOT $15::boolean THEN now() ELSE total_anchor_at END,cost_basis=$13,enforcement_mode=$14,throttle_percent=$16,throttle_requests_per_minute=$17,throttle_tokens_per_minute=$18,rollover_overspend=$19,rollover_unused_cap=$20 WHERE id=$5", input.Name, input.DailyCostLimit, input.MonthlyCostLimit, etag, id, input.LimitTemplate, input.RequestsPerMinute, input.TokensPerMinute, input.MaxConcurrency, input.WeeklyCostLimit, input.TotalCostLimit, input.BudgetDuration, input.CostBasis, input.EnforcementMode, current.hadTotal, input.ThrottlePercent, input.ThrottleRequestsPerMinute, input.ThrottleTokensPerMinute, input.RolloverOverspend, input.RolloverUnusedCap); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		_, err = release.AdvanceAuthority(r.Context(), tx)
		return httpkit.Detail(map[string]any{"etag": etag}, etag), access.Event{
			Action:   "budget_group.update",
			Resource: "budget_group",
			ID:       id,
			Before:   json.RawMessage(current.fields),
			After:    input,
		}, err
	})
}

type budgetGroupState struct {
	projectID *string
	fields    []byte
	hadTotal  bool
}

func (g budgetGroupState) patched(patch map[string]json.RawMessage) (budgetGroupInput, error) {
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(g.fields, &merged); err != nil {
		return budgetGroupInput{}, err
	}
	maps.Copy(merged, patch)
	data, err := json.Marshal(merged)
	if err != nil {
		return budgetGroupInput{}, err
	}
	var input budgetGroupInput
	if err := json.Unmarshal(data, &input); err != nil {
		return budgetGroupInput{}, problem.Invalid("budget_group", "Invalid budget group value.")
	}
	return input, validateAndNormalizeBudgetGroup(&input)
}
