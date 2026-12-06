use crate::behavior::FallbackStep;
use crate::types::Route;

#[derive(Debug, Clone)]
struct RouteWalkFrame {
    route: Route,
    conditions: Vec<String>,
    next: usize,
}

#[derive(Debug, Clone)]
pub struct RouteWalk {
    trail: Vec<Route>,
    visited: Vec<String>,
    frames: Vec<RouteWalkFrame>,
}

impl RouteWalk {
    pub fn new(route: Route) -> Self {
        let slug = route.slug.clone();
        Self {
            trail: vec![route],
            visited: vec![slug],
            frames: Vec::new(),
        }
    }

    pub fn visited(&self, slug: &str) -> bool {
        self.visited.iter().any(|s| s == slug)
    }

    pub fn move_to(&self, route: Route, delegated: bool) -> Self {
        let mut visited = self.visited.clone();
        visited.push(route.slug.clone());
        let trail = if delegated {
            let mut next_trail = self.trail.clone();
            next_trail.push(route);
            next_trail
        } else {
            vec![route]
        };
        Self {
            trail,
            visited,
            frames: self.frames.clone(),
        }
    }

    pub fn failed(&self, conditions: &[String]) -> Self {
        let mut frames = self.frames.clone();
        for route in &self.trail {
            if route.behavior.fallbacks.is_empty()
                || frames.iter().any(|frame| frame.route.slug == route.slug)
            {
                continue;
            }
            frames.push(RouteWalkFrame {
                route: route.clone(),
                conditions: conditions.to_vec(),
                next: 0,
            });
        }
        Self {
            trail: self.trail.clone(),
            visited: self.visited.clone(),
            frames,
        }
    }

    pub fn next_step(&self) -> (Self, Option<FallbackStep>) {
        let mut walk = self.clone();
        while let Some(mut top) = walk.frames.pop() {
            if top.next >= top.route.behavior.fallbacks.len() {
                continue;
            }
            let fallback = top.route.behavior.fallbacks[top.next].clone();
            let from = top.route.slug.clone();
            let met = fallback.met(&top.conditions);
            top.next += 1;
            walk.frames.push(top);
            if !met.is_empty() {
                return (
                    walk,
                    Some(FallbackStep {
                        from,
                        route: fallback.route,
                        conditions: met,
                        outcome: String::new(),
                    }),
                );
            }
        }
        (walk, None)
    }

    pub fn pending(&self) -> Vec<FallbackStep> {
        let pending = self.failed(&[]);
        let mut out = Vec::new();
        for frame in pending.frames.iter().rev() {
            for fallback in &frame.route.behavior.fallbacks[frame.next..] {
                out.push(FallbackStep {
                    from: frame.route.slug.clone(),
                    route: fallback.route.clone(),
                    conditions: fallback.on.clone(),
                    outcome: String::new(),
                });
            }
        }
        out
    }

    pub fn may_leave(&self) -> bool {
        !self.frames.is_empty()
            || self.trail.len() > 1
            || (self.trail.len() == 1 && !self.trail[0].behavior.fallbacks.is_empty())
    }
}
