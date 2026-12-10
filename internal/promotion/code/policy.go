package code

import (
	"context"
	"iter"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/admin"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
)

type Policy struct {
	Pool                    string
	Models                  []string
	Enabled                 bool
	ModelPools              map[string][]string
	Aliases                 map[string]string
	InitialRecoveryAttempts int
	ModelRewriting          bool
	CodexCLIIdentity        bool
	ChatToCodex             bool
	MessagesToCodex         bool
	ChatToAntigravity       bool
	PaidParticipation       bool
	PaidTargets             map[string]PaidTarget
	PaidFallbackTargets     map[string]PaidTarget
	Tools                   *code.ResearchTools
	MaxBodyBytes            *int64
}

func policyOf(e contract.ConfigurationCodeRoutePolicy) Policy {
	return Policy{
		Pool: e.Pool.String(), Models: ptr.NonNil(slices.Clone(e.Models)), Enabled: e.Enabled,
		ModelPools: ptr.NonNilMap(maps.Clone(ptr.Value(e.ModelPools))), Aliases: ptr.NonNilMap(maps.Clone(ptr.Value(e.Aliases))), InitialRecoveryAttempts: ptr.Value(e.InitialRecoveryAttempts),
		ModelRewriting: ptr.Value(e.ModelRewriting), CodexCLIIdentity: ptr.Value(e.CodexCliIdentity), ChatToCodex: ptr.Value(e.ChatToCodex), MessagesToCodex: ptr.Value(e.MessagesToCodex),
		ChatToAntigravity: ptr.Value(e.ChatToAntigravity), PaidParticipation: ptr.Value(e.PaidParticipation),
		PaidTargets: promotion.MapValues(ptr.Value(e.PaidTargets), targetOf), PaidFallbackTargets: promotion.MapValues(ptr.Value(e.PaidFallbackTargets), targetOf),
		Tools: toolsOf(httpkit.Pointer(e.Tools)), MaxBodyBytes: widened(httpkit.Pointer(e.MaxBodyBytes)),
	}
}

func toolsOf(tools *contract.CodeResearchTools) *code.ResearchTools {
	if tools == nil {
		return nil
	}
	return &code.ResearchTools{AccountID: tools.AccountId.String(), Services: promotion.Map(tools.Services, func(s contract.CodeResearchToolsServices) string { return string(s) })}
}

func widened(limit *int) *int64 {
	if limit == nil {
		return nil
	}
	return new(int64(*limit))
}

func (p Policy) input(project, slug, pool string, tools *code.ResearchTools, targets, fallback map[string]code.PaidTarget) admin.CodeRouteInput {
	return admin.CodeRouteInput{
		ProjectID: project, Slug: slug, PoolID: pool, Models: ptr.NonNil(slices.Clone(p.Models)), Enabled: p.Enabled,
		ModelPools: ptr.NonNilMap(maps.Clone(p.ModelPools)), Aliases: ptr.NonNilMap(maps.Clone(p.Aliases)), InitialRecoveryAttempts: p.InitialRecoveryAttempts,
		ModelRewriting: p.ModelRewriting, CodexCLIIdentity: p.CodexCLIIdentity, ChatToCodex: p.ChatToCodex, MessagesToCodex: p.MessagesToCodex,
		ChatToAntigravity: p.ChatToAntigravity, PaidParticipation: p.PaidParticipation,
		PaidTargets: ptr.NonNilMap(maps.Clone(targets)), PaidFallbackTargets: ptr.NonNilMap(maps.Clone(fallback)), Tools: cloned(tools), MaxBodyBytes: p.MaxBodyBytes,
	}
}

func inputOf(route code.Route) admin.CodeRouteInput {
	return stored(route, nil, nil).input(route.ProjectID, route.Slug, route.PoolID, route.Tools, route.PaidTargets, route.PaidFallbackTargets)
}

func stored(route code.Route, targets, fallback map[string]PaidTarget) Policy {
	return Policy{
		Pool: route.PoolID, Models: route.Models, Enabled: route.Enabled, ModelPools: route.ModelPools, Aliases: route.Aliases, InitialRecoveryAttempts: route.InitialRecoveryAttempts,
		ModelRewriting: route.ModelRewriting, CodexCLIIdentity: route.CodexCLIIdentity, ChatToCodex: route.ChatToCodex, MessagesToCodex: route.MessagesToCodex,
		ChatToAntigravity: route.ChatToAntigravity, PaidParticipation: route.PaidParticipation,
		PaidTargets: targets, PaidFallbackTargets: fallback, Tools: cloned(route.Tools), MaxBodyBytes: route.MaxBodyBytes,
	}
}

func portablePolicy(route code.Route, slots map[string]PaidTarget) (Policy, error) {
	targets, err := portableTargets(route.PaidTargets, slots)
	if err != nil {
		return Policy{}, err
	}
	fallback, err := portableTargets(route.PaidFallbackTargets, slots)
	return stored(route, targets, fallback), err
}

func (p Policy) resolve(ctx context.Context, q database.Queryer, slug, projectID string, in scope) (admin.CodeRouteInput, error) {
	targets, err := resolveTargets(ctx, q, p.PaidTargets, projectID, in.bindings.credentials)
	if err != nil {
		return admin.CodeRouteInput{}, err
	}
	fallback, err := resolveTargets(ctx, q, p.PaidFallbackTargets, projectID, in.bindings.credentials)
	if err != nil {
		return admin.CodeRouteInput{}, err
	}
	return p.input(projectID, slug, destinations(in.pools)[p.Pool], onAccount(p.Tools, destinations(in.accounts)), targets, fallback), nil
}

func onAccount(tools *code.ResearchTools, accounts map[string]string) *code.ResearchTools {
	if tools == nil {
		return nil
	}
	return &code.ResearchTools{AccountID: accounts[tools.AccountID], Services: tools.Services}
}

func cloned(tools *code.ResearchTools) *code.ResearchTools {
	if tools == nil {
		return nil
	}
	return &code.ResearchTools{AccountID: tools.AccountID, Services: ptr.NonNil(slices.Clone(tools.Services))}
}

func (p Policy) paidTargets() iter.Seq2[string, PaidTarget] {
	return func(yield func(string, PaidTarget) bool) {
		for _, targets := range []map[string]PaidTarget{p.PaidTargets, p.PaidFallbackTargets} {
			for _, model := range slices.Sorted(maps.Keys(targets)) {
				if !yield(model, targets[model]) {
					return
				}
			}
		}
	}
}

func (p Policy) targets(provider string) bool {
	for _, target := range p.paidTargets() {
		if target.Provider == provider {
			return true
		}
	}
	return false
}

func renderPolicy(p Policy) (contract.ConfigurationCodeRoutePolicy, error) {
	pool, err := uuid.Parse(p.Pool)
	if err != nil {
		return contract.ConfigurationCodeRoutePolicy{}, err
	}
	tools, err := renderTools(p.Tools)
	if err != nil {
		return contract.ConfigurationCodeRoutePolicy{}, err
	}
	return contract.ConfigurationCodeRoutePolicy{
		Pool: pool, Models: ptr.NonNil(slices.Clone(p.Models)), Enabled: p.Enabled,
		ModelPools: new(ptr.NonNilMap(maps.Clone(p.ModelPools))), Aliases: new(ptr.NonNilMap(maps.Clone(p.Aliases))), InitialRecoveryAttempts: new(p.InitialRecoveryAttempts),
		ModelRewriting: new(p.ModelRewriting), CodexCliIdentity: new(p.CodexCLIIdentity), ChatToCodex: new(p.ChatToCodex), MessagesToCodex: new(p.MessagesToCodex),
		ChatToAntigravity: new(p.ChatToAntigravity), PaidParticipation: new(p.PaidParticipation),
		PaidTargets: new(promotion.MapValues(p.PaidTargets, PaidTarget.render)), PaidFallbackTargets: new(promotion.MapValues(p.PaidFallbackTargets, PaidTarget.render)),
		Tools: tools, MaxBodyBytes: narrowed(p.MaxBodyBytes),
	}, nil
}

func renderTools(tools *code.ResearchTools) (nullable.Nullable[contract.CodeResearchTools], error) {
	if tools == nil {
		return nullable.Nullable[contract.CodeResearchTools]{}, nil
	}
	account, err := uuid.Parse(tools.AccountID)
	services := promotion.Map(tools.Services, func(s string) contract.CodeResearchToolsServices { return contract.CodeResearchToolsServices(s) })
	return nullable.NewNullableWithValue(contract.CodeResearchTools{AccountId: account, Services: services}), err
}

func narrowed(limit *int64) nullable.Nullable[int] {
	if limit == nil {
		return nullable.Nullable[int]{}
	}
	return nullable.NewNullableWithValue(int(*limit))
}
