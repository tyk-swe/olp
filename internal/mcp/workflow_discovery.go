package mcp

import (
	"context"
	"slices"
	"time"

	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type WorkflowResolver interface {
	Resolve(context.Context, keyauthority.Authority, *release.Release, []string) ([]WorkflowTool, error)
}

type discoveredToolset struct {
	permitted bool
	tools     []WorkflowTool
}

type WorkflowDiscoveryInput struct {
	Resolver  WorkflowResolver
	Authority keyauthority.Authority
	Release   *release.Release
	Route     routing.Route
	Serving   routing.Route
	Surface   string
	Bounds    limits.WorkflowBounds
	Available bool
	Now       time.Time
}

func DescribeWorkflow(ctx context.Context, in WorkflowDiscoveryInput) *routing.WorkflowCapability {
	return describeWorkflow(ctx, in, in.Bounds, func(mode string) bool {
		return workflowServingRouteAllowed(in.Authority, in.Serving, in.Now) && workflowTargetSupports(in.Release.Snapshot(), in.Serving, in.Surface, mode, nil)
	})
}

func DescribeReachableWorkflow(ctx context.Context, in WorkflowDiscoveryInput) *routing.WorkflowCapability {
	return describeWorkflow(ctx, in, limits.ResolveWorkflowBounds(nil, in.Route.RunLimits, in.Authority.Policy.RunLimits, nil), func(mode string) bool {
		supported, _ := workflowReachableMode(in.Release.Snapshot(), in.Authority, in.Route, in.Surface, mode, nil, in.Now)
		return supported
	})
}

func describeWorkflow(ctx context.Context, in WorkflowDiscoveryInput, bounds limits.WorkflowBounds, supports func(string) bool) *routing.WorkflowCapability {
	if in.Route.ToolExecution != "gateway" || in.Route.Fidelity.Strict() || !in.Authority.Allows("inference", in.Route.Slug, in.Route.ProjectID, in.Now) || in.Resolver == nil || in.Release == nil || in.Release.Snapshot() == nil {
		return nil
	}
	sets := slices.Collect(func(yield func(discoveredToolset) bool) {
		for _, id := range in.Route.Toolsets {
			if in.Route.ProjectID == nil || !in.Authority.AllowsResource("tools", id, *in.Route.ProjectID, in.Now) {
				if !yield(discoveredToolset{}) {
					return
				}
				continue
			}
			tools, err := in.Resolver.Resolve(ctx, in.Authority, in.Release, []string{id})
			if !yield(discoveredToolset{permitted: err == nil, tools: tools}) {
				return
			}
		}
	})
	allowed := defaultToolsetsAllowed(ctx, in.Resolver, in.Authority, in.Release, in.Route.Toolsets, sets)
	tools := append([]routing.WorkflowCapabilityTool{}, slices.Collect(func(yield func(routing.WorkflowCapabilityTool) bool) {
		for _, set := range sets {
			if !set.permitted {
				continue
			}
			for _, tool := range set.tools {
				if !yield(routing.WorkflowCapabilityTool{ToolsetID: tool.ToolsetID, RevisionID: tool.RevisionID, Alias: tool.Definition.Alias, Name: tool.Definition.Name, Classification: workflowClassification(tool.Definition.Classification), UnitPrice: tool.Definition.UnitPrice}) {
					return
				}
			}
		}
	})...)
	modes := append([]string{}, slices.Collect(func(yield func(string) bool) {
		for _, mode := range []string{"unary", "streaming"} {
			if supports(mode) && !yield(mode) {
				return
			}
		}
	})...)
	return &routing.WorkflowCapability{Enabled: in.Available && len(modes) > 0, DefaultToolsetsAllowed: allowed, Limits: bounds, CertifiedModes: modes, Tools: tools}
}

func workflowClassification(classification string) string {
	if classification == "" {
		return "approval_required"
	}
	return classification
}

func workflowServingRouteAllowed(authority keyauthority.Authority, route routing.Route, now time.Time) bool {
	return !route.Fidelity.Strict() && slices.Contains(route.Operations, "generation") && authority.Allows("inference", route.Slug, route.ProjectID, now)
}

func workflowTargetSupports(snapshot *routing.View, route routing.Route, surface, mode string, tags []string) bool {
	return slices.ContainsFunc(route.Targets, func(target routing.Target) bool {
		if !workflowTargetMatches(target, tags) {
			return false
		}
		provider, ok := snapshot.LookupProvider(target.ProviderID)
		return ok && provider.Enabled() && provider.SupportsToolCalls(target.ProviderModel, surface, mode) && provider.Connector().Supports("generation", surface, mode)
	})
}

func workflowTargetMatches(target routing.Target, tags []string) bool {
	return target.Shadow == nil && target.MatchesTags(tags)
}

func workflowTargetCanExceedContext(snapshot *routing.View, route routing.Route, surface, mode string, tags []string) bool {
	return slices.ContainsFunc(route.Targets, func(target routing.Target) bool {
		if !workflowTargetMatches(target, tags) {
			return false
		}
		provider, ok := snapshot.LookupProvider(target.ProviderID)
		if !ok || !provider.Enabled() || !provider.Supports(target.ProviderModel, "generation", surface, mode) {
			return false
		}
		metadata, valid := provider.Metadata(target.ProviderModel)
		return valid && metadata.Validate() == nil && (metadata.ContextLength != nil || metadata.MaxOutputTokens != nil)
	})
}

func workflowReachableMode(snapshot *routing.View, authority keyauthority.Authority, route routing.Route, surface, mode string, path []string, now time.Time) (eligible, mayFallback bool) {
	if slices.Contains(path, route.Slug) || !workflowServingRouteAllowed(authority, route, now) {
		return false, false
	}
	nextPath := append(slices.Clone(path), route.Slug)
	supported, canFallback := workflowSelectorsSupport(snapshot, authority, route, route.Selectors, surface, mode, nextPath, now)
	if supported || !canFallback {
		return supported, canFallback
	}
	return slices.ContainsFunc(route.Fallbacks, func(fallback routing.Fallback) bool {
		if !slices.Contains(fallback.On, routing.FallbackContextWindow) {
			return false
		}
		next, ok := snapshot.FindRoute(fallback.Route)
		if !ok {
			return false
		}
		supported, _ := workflowReachableMode(snapshot, authority, next, surface, mode, nextPath, now)
		return supported
	}), true
}

func workflowSelectorsSupport(snapshot *routing.View, authority keyauthority.Authority, route routing.Route, selectors []routing.Selector, surface, mode string, path []string, now time.Time) (eligible, mayFallback bool) {
	if len(selectors) == 0 {
		return workflowTargetSupports(snapshot, route, surface, mode, nil), workflowTargetCanExceedContext(snapshot, route, surface, mode, nil)
	}
	selector := selectors[0]
	if !selector.When.MatchesMode("generation", mode == "streaming") {
		return workflowSelectorsSupport(snapshot, authority, route, selectors[1:], surface, mode, path, now)
	}
	if selector.Route != "" {
		next, ok := snapshot.FindRoute(selector.Route)
		if !ok || !slices.Contains(next.Operations, "generation") || !authority.Allows("inference", next.Slug, next.ProjectID, now) {
			return workflowSelectorsSupport(snapshot, authority, route, selectors[1:], surface, mode, path, now)
		}
		supported, canFallback := workflowReachableMode(snapshot, authority, next, surface, mode, path, now)
		if supported || selector.When.MatchesEveryInput() {
			return supported, canFallback
		}
		laterSupported, laterCanFallback := workflowSelectorsSupport(snapshot, authority, route, selectors[1:], surface, mode, path, now)
		return laterSupported, canFallback || laterCanFallback
	} else if workflowTargetSupports(snapshot, route, surface, mode, selector.Tags) {
		return true, false
	}
	if selector.When.MatchesEveryInput() {
		return false, workflowTargetCanExceedContext(snapshot, route, surface, mode, selector.Tags)
	}
	supported, canFallback := workflowSelectorsSupport(snapshot, authority, route, selectors[1:], surface, mode, path, now)
	return supported, canFallback || workflowTargetCanExceedContext(snapshot, route, surface, mode, selector.Tags)
}

func defaultToolsetsAllowed(ctx context.Context, resolver WorkflowResolver, authority keyauthority.Authority, release *release.Release, selected []string, sets []discoveredToolset) bool {
	if slices.ContainsFunc(sets, func(set discoveredToolset) bool { return !set.permitted }) {
		return false
	}
	_, err := resolver.Resolve(ctx, authority, release, selected)
	return err == nil
}
