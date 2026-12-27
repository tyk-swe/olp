package routing

import (
	"slices"
	"testing"
)

func TestRouteWalkKeyFallbacksAheadOfRouteFallbacks(t *testing.T) {
	t.Parallel()

	primary := &Route{
		Slug:      "chat",
		Fallbacks: []Fallback{{Route: "route-backup", On: []string{FallbackBudget}}},
	}
	extra := []Fallback{
		{Route: "key-fb-1", On: []string{FallbackBudget}},
		{Route: "key-fb-2", On: []string{FallbackBudget}},
		{Route: "key-fb-3", On: []string{FallbackBudget}},
		{Route: "key-fb-4", On: []string{FallbackBudget}},
	}
	walk := NewRouteWalk(primary).FailedWith([]string{FallbackBudget, FallbackExhausted}, extra)

	var routes []string
	for {
		next, step, ok := walk.Next()
		walk = next
		if !ok {
			break
		}
		if step.From != "chat" || !slices.Equal(step.Conditions, []string{FallbackBudget}) {
			t.Fatalf("unexpected step %+v", step)
		}
		routes = append(routes, step.Route)
		// Simulate adopting a sibling fallback that fails without its own fallbacks,
		// ensuring sibling backtracking still reaches all 4 key fallbacks and then route-backup.
		walk = walk.Move(&Route{Slug: step.Route}, false).Failed([]string{FallbackBudget})
	}
	want := []string{"key-fb-1", "key-fb-2", "key-fb-3", "key-fb-4", "route-backup"}
	if !slices.Equal(routes, want) {
		t.Fatalf("walk order = %v, want %v", routes, want)
	}
}

func TestRouteWalkMaxRouteDepthAndConcreteWildcardSlugs(t *testing.T) {
	t.Parallel()

	r1 := &Route{Slug: "r1"}
	r2 := &Route{Slug: "r2"}
	r3 := &Route{Slug: "r3"}

	// Chain depth 1 (r1) -> depth 2 (r2) -> depth 3 (r3); r3 must not descend to r4.
	walk := NewRouteWalk(r1).FailedWith([]string{FallbackBudget}, []Fallback{{Route: "r2", On: []string{FallbackBudget}}})
	walk, step, ok := walk.Next()
	if !ok || step.Route != "r2" {
		t.Fatalf("step 1 = (%+v, %v), want r2", step, ok)
	}
	walk = walk.Move(r2, false).FailedWith([]string{FallbackBudget}, []Fallback{{Route: "r3", On: []string{FallbackBudget}}})
	walk, step, ok = walk.Next()
	if !ok || step.Route != "r3" {
		t.Fatalf("step 2 = (%+v, %v), want r3", step, ok)
	}
	walk = walk.Move(r3, false).FailedWith([]string{FallbackBudget}, []Fallback{{Route: "r4", On: []string{FallbackBudget}}})
	if _, step, ok := walk.Next(); ok {
		t.Fatalf("exceeded MaxRouteDepth (%d): got step %+v", MaxRouteDepth, step)
	}

	// Wildcard route with distinct concrete model suffixes.
	wild := &Route{Slug: "openai/*"}
	w := NewRouteWalkAt(wild, "openai/gpt-4o")
	if !w.Visited("openai/gpt-4o") || w.Visited("openai/gpt-4o-mini") {
		t.Fatalf("unexpected wildcard visited state: primary=%v fallback=%v", w.Visited("openai/gpt-4o"), w.Visited("openai/gpt-4o-mini"))
	}
	w = w.MoveTo(wild, "openai/gpt-4o-mini", false)
	if !w.Visited("openai/gpt-4o") || !w.Visited("openai/gpt-4o-mini") {
		t.Fatalf("expected both concrete wildcard slugs visited")
	}
}
