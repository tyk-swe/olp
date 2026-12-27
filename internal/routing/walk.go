package routing

import "slices"

type RouteWalk struct {
	trail     []*Route
	visited   []string
	frames    []routeWalkFrame
	depth     int
	nextDepth int
}

type routeWalkFrame struct {
	from       string
	fallbacks  []Fallback
	conditions []string
	next       int
	depth      int
	extra      bool
}

func NewRouteWalk(route *Route) RouteWalk {
	return NewRouteWalkAt(route, route.Slug)
}

func NewRouteWalkAt(route *Route, slug string) RouteWalk {
	if slug == "" {
		slug = route.Slug
	}
	return RouteWalk{trail: []*Route{route}, visited: []string{slug}, depth: 1}
}

func (w RouteWalk) Visited(slug string) bool {
	return slices.Contains(w.visited, slug)
}

func (w RouteWalk) Move(route *Route, delegated bool) RouteWalk {
	return w.MoveTo(route, route.Slug, delegated)
}

func (w RouteWalk) MoveTo(route *Route, slug string, delegated bool) RouteWalk {
	if slug == "" {
		slug = route.Slug
	}
	visited := append(slices.Clone(w.visited), slug)
	if delegated {
		depth := w.depth + 1
		if depth <= 1 {
			depth = 2
		}
		return RouteWalk{trail: append(slices.Clone(w.trail), route), visited: visited, frames: w.frames, depth: depth}
	}
	depth := w.nextDepth
	if depth == 0 {
		depth = w.depth + 1
	}
	return RouteWalk{trail: []*Route{route}, visited: visited, frames: w.frames, depth: depth}
}

func (w RouteWalk) Failed(conditions []string) RouteWalk {
	return w.FailedWith(conditions, nil)
}

// FailedWith records route-level fallbacks for the current trail and, when
// extra fallbacks (such as per-key budget fallbacks) are supplied, pushes them
// ahead of route-level fallbacks while respecting MaxRouteDepth.
func (w RouteWalk) FailedWith(conditions []string, extra []Fallback) RouteWalk {
	depth := w.depth
	if depth == 0 && len(w.trail) > 0 {
		depth = 1
	}
	if depth >= MaxRouteDepth {
		return w
	}
	frames := appendWalkFrames(w.frames, w.trail, conditions, depth)
	if len(extra) > 0 && len(w.trail) > 0 {
		current := w.trail[len(w.trail)-1]
		frame := routeWalkFrame{
			from:       current.Slug,
			fallbacks:  slices.Clone(extra),
			conditions: slices.Clone(conditions),
			depth:      depth,
			extra:      true,
		}
		frames = append(slices.Clone(frames), frame)
	}
	return RouteWalk{trail: w.trail, visited: w.visited, frames: frames, depth: depth}
}

func appendWalkFrames(frames []routeWalkFrame, routes []*Route, conditions []string, depth int) []routeWalkFrame {
	if len(routes) == 0 {
		return frames
	}
	route := routes[0]
	if len(route.Fallbacks) == 0 || slices.ContainsFunc(frames, func(frame routeWalkFrame) bool { return !frame.extra && frame.from == route.Slug }) {
		return appendWalkFrames(frames, routes[1:], conditions, depth)
	}
	frameDepth := max(depth-len(routes)+1, 1)
	frame := routeWalkFrame{from: route.Slug, fallbacks: route.Fallbacks, conditions: slices.Clone(conditions), depth: frameDepth}
	return appendWalkFrames(append(slices.Clone(frames), frame), routes[1:], conditions, depth)
}

func (w RouteWalk) Next() (RouteWalk, FallbackStep, bool) {
	if len(w.frames) == 0 {
		return w, FallbackStep{}, false
	}
	top := w.frames[len(w.frames)-1]
	prior := w.frames[:len(w.frames)-1]
	if top.next == len(top.fallbacks) || top.depth >= MaxRouteDepth {
		return (RouteWalk{trail: w.trail, visited: w.visited, frames: prior, depth: w.depth}).Next()
	}
	fallback := top.fallbacks[top.next]
	frame := routeWalkFrame{from: top.from, fallbacks: top.fallbacks, conditions: top.conditions, next: top.next + 1, depth: top.depth, extra: top.extra}
	next := RouteWalk{trail: w.trail, visited: w.visited, frames: append(slices.Clone(prior), frame), depth: w.depth, nextDepth: top.depth + 1}
	met := fallback.Met(top.conditions)
	if len(met) == 0 {
		return next.Next()
	}
	return next, FallbackStep{From: top.from, Route: fallback.Route, Conditions: met}, true
}

func (w RouteWalk) MayLeave() bool {
	return len(w.frames) > 0 || len(w.trail) > 1 || len(w.trail) == 1 && len(w.trail[0].Fallbacks) > 0
}
