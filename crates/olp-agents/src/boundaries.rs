use olp_domain::attribution::DELEGATION_PAIR_KEY;
use olp_domain::authority::{AdmissionLimits, Authority, BudgetPolicy, CostBasis};
use olp_limits::{
    Basis, Boundary, CostBudget, Owner, OwnerKind, aggregate_budget_id, aggregate_budget_lookup,
    attribution_budget_id, budget_group_lookup, end_user_key_id, end_user_lookup,
    end_user_project_id, key_route_budget_id,
};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AggregateAccount {
    pub level: String,
    pub key: String,
    pub value: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CostBoundary {
    pub owner: Owner,
    pub lookup: String,
    pub budget: Option<CostBudget>,
    pub aggregate: Option<AggregateAccount>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct CostBoundaries {
    pub boundaries: Vec<CostBoundary>,
    pub resolved: bool,
}

impl CostBoundaries {
    pub fn cost_budgeted(&self) -> bool {
        self.boundaries.iter().any(|b| b.budget.is_some())
    }

    pub fn owners(&self) -> Vec<Owner> {
        self.boundaries.iter().map(|b| b.owner.clone()).collect()
    }

    pub fn admissions(&self) -> Vec<Boundary> {
        self.boundaries
            .iter()
            .map(|b| Boundary {
                owner: b.owner.clone(),
                budget: b.budget.clone(),
            })
            .collect()
    }
}

pub fn cost_boundaries_for(authority: &Authority, route: &str) -> CostBoundaries {
    let Some(aggregates) = aggregate_boundaries(authority) else {
        return CostBoundaries::default();
    };
    let Some(attributed) = attribution_boundaries(authority) else {
        return CostBoundaries::default();
    };
    let Some(end_users) = end_user_boundaries(authority) else {
        return CostBoundaries::default();
    };
    let mut boundaries = vec![key_cost_boundary(authority)];
    if let Some(agent_b) = delegation_agent_boundary(authority) {
        boundaries.push(agent_b);
    }
    if let Some(group_b) = group_boundary(authority) {
        boundaries.push(group_b);
    }
    if let Some(route_b) = route_boundary(authority, route) {
        boundaries.push(route_b);
    }
    boundaries.extend(aggregates);
    boundaries.extend(attributed);
    boundaries.extend(end_users);
    CostBoundaries {
        boundaries,
        resolved: true,
    }
}

fn basis_from_str(raw: &str) -> Basis {
    if raw == "charge" {
        Basis::Charge
    } else {
        Basis::Cost
    }
}

const fn basis_from_cost(basis: CostBasis) -> Basis {
    match basis {
        CostBasis::Charge => Basis::Charge,
        CostBasis::Cost => Basis::Cost,
    }
}

fn build_boundary(
    authority: &Authority,
    owner: Owner,
    lookup: String,
    daily: Option<String>,
    weekly: Option<String>,
    monthly: Option<String>,
    aggregate: Option<AggregateAccount>,
) -> CostBoundary {
    let increases = authority
        .budget_increases
        .get(&owner.id)
        .cloned()
        .unwrap_or_default();
    let budget = CostBudget::new(owner.clone(), daily, weekly, monthly, increases);
    CostBoundary {
        owner,
        lookup,
        budget,
        aggregate,
    }
}

fn key_cost_boundary(authority: &Authority) -> CostBoundary {
    let owner = Owner::new(
        &authority.id,
        OwnerKind::Key,
        basis_from_str(&authority.policy.cost_basis),
    );
    build_boundary(
        authority,
        owner,
        authority.limits_lookup().to_owned(),
        authority.policy.daily_cost_limit.clone(),
        authority.policy.weekly_cost_limit.clone(),
        authority.policy.monthly_cost_limit.clone(),
        None,
    )
}

fn delegation_agent_boundary(authority: &Authority) -> Option<CostBoundary> {
    let agent = authority.delegation_agent_limits.as_ref()?;
    let owner = Owner::new(
        &agent.id,
        OwnerKind::Key,
        basis_from_str(&agent.limits.cost_basis),
    );
    Some(build_boundary(
        authority,
        owner,
        agent.lookup_id.clone(),
        agent.limits.daily_cost_limit.clone(),
        agent.limits.weekly_cost_limit.clone(),
        agent.limits.monthly_cost_limit.clone(),
        None,
    ))
}

fn group_boundary(authority: &Authority) -> Option<CostBoundary> {
    let group_id = authority.budget_group_id.as_deref()?;
    let budgeted = authority.budget_group_daily_cost_limit.is_some()
        || authority.budget_group_weekly_cost_limit.is_some()
        || authority.budget_group_monthly_cost_limit.is_some();
    if !budgeted {
        return None;
    }
    let owner = Owner::new(
        group_id,
        OwnerKind::Group,
        basis_from_str(&authority.budget_group_cost_basis),
    );
    Some(build_boundary(
        authority,
        owner,
        budget_group_lookup(group_id),
        authority.budget_group_daily_cost_limit.clone(),
        authority.budget_group_weekly_cost_limit.clone(),
        authority.budget_group_monthly_cost_limit.clone(),
        None,
    ))
}

fn route_boundary(authority: &Authority, route: &str) -> Option<CostBoundary> {
    if route.is_empty() {
        return None;
    }
    let policy = authority.policy.route_limits.get(route)?;
    if !policy.is_cost_budgeted() {
        return None;
    }
    let id = key_route_budget_id(&authority.id, route);
    let owner = Owner::new(
        &id,
        OwnerKind::Aggregate,
        basis_from_str(&policy.cost_basis),
    );
    Some(build_boundary(
        authority,
        owner,
        aggregate_budget_lookup(&id),
        policy.daily_cost_limit.clone(),
        policy.weekly_cost_limit.clone(),
        policy.monthly_cost_limit.clone(),
        None,
    ))
}

fn aggregate_boundaries(authority: &Authority) -> Option<Vec<CostBoundary>> {
    let levels: [(&str, Option<&str>, Option<&BudgetPolicy>); 3] = [
        (
            "installation",
            (!authority.installation_id.is_empty()).then_some(authority.installation_id.as_str()),
            authority.installation_budget.as_ref(),
        ),
        (
            "organization",
            authority.organization_id.as_deref(),
            authority.organization_budget.as_ref(),
        ),
        (
            "project",
            authority.project_id.as_deref(),
            authority.project_budget.as_ref(),
        ),
    ];
    let mut out = Vec::new();
    for (level, subject, policy) in levels {
        let Some(policy) = policy.filter(|p| p.is_limited()) else {
            continue;
        };
        let subject = subject.filter(|s| !s.is_empty())?;
        let id = aggregate_budget_id(level, subject);
        let owner = Owner::new(&id, OwnerKind::Aggregate, basis_from_cost(policy.basis()));
        out.push(build_boundary(
            authority,
            owner,
            aggregate_budget_lookup(&id),
            policy.daily_cost_limit.clone(),
            policy.weekly_cost_limit.clone(),
            policy.monthly_cost_limit.clone(),
            Some(AggregateAccount {
                level: level.to_owned(),
                key: subject.to_owned(),
                value: String::new(),
            }),
        ));
    }
    Some(out)
}

fn attribution_boundaries(authority: &Authority) -> Option<Vec<CostBoundary>> {
    let mut out = Vec::new();
    let labels = authority.budget_attribution();
    for (key, value) in &labels {
        let Some(policy) = authority
            .project_attribution_budgets
            .get(key)
            .and_then(|values| values.get(value))
            .filter(|p| p.is_limited())
        else {
            continue;
        };
        let project_id = authority.project_id.as_deref()?;
        let id = attribution_budget_id(project_id, key, value);
        let owner = Owner::new(&id, OwnerKind::Aggregate, basis_from_cost(policy.basis()));
        out.push(build_boundary(
            authority,
            owner,
            aggregate_budget_lookup(&id),
            policy.daily_cost_limit.clone(),
            policy.weekly_cost_limit.clone(),
            policy.monthly_cost_limit.clone(),
            Some(AggregateAccount {
                level: "attribution".to_owned(),
                key: key.clone(),
                value: value.clone(),
            }),
        ));
    }
    let has_pair_policy = authority
        .project_attribution_budgets
        .get(DELEGATION_PAIR_KEY)
        .and_then(|values| values.get(&authority.delegation_pair_digest))
        .is_some_and(BudgetPolicy::is_limited);
    if !authority.delegation_pair_digest.is_empty() && !has_pair_policy {
        let project_id = authority.project_id.as_deref()?;
        let id = attribution_budget_id(
            project_id,
            DELEGATION_PAIR_KEY,
            &authority.delegation_pair_digest,
        );
        let owner = Owner::new(&id, OwnerKind::Aggregate, Basis::Cost);
        out.push(build_boundary(
            authority,
            owner,
            aggregate_budget_lookup(&id),
            None,
            None,
            None,
            Some(AggregateAccount {
                level: "attribution".to_owned(),
                key: DELEGATION_PAIR_KEY.to_owned(),
                value: authority.delegation_pair_digest.clone(),
            }),
        ));
    }
    Some(out)
}

fn end_user_boundaries(authority: &Authority) -> Option<Vec<CostBoundary>> {
    let mut out = Vec::new();
    if authority.end_user_digest.is_empty() {
        return Some(out);
    }
    let default_limits = AdmissionLimits::default();
    let project_limits = authority
        .project_end_user_policy
        .as_ref()
        .map_or(&default_limits, |p| p.limits(&authority.end_user_digest));
    let key_limits = authority
        .policy
        .end_user_policy
        .as_ref()
        .map_or(&default_limits, |p| p.limits(&authority.end_user_digest));
    if project_limits.is_cost_budgeted() {
        let project_id = authority.project_id.as_deref()?;
        let owner_id = end_user_project_id(project_id, &authority.end_user_digest);
        out.push(end_user_boundary(authority, &owner_id, project_limits));
    }
    if key_limits.is_cost_budgeted() {
        let owner_id = end_user_key_id(&authority.id, &authority.end_user_digest);
        out.push(end_user_boundary(authority, &owner_id, key_limits));
    }
    Some(out)
}

fn end_user_boundary(
    authority: &Authority,
    owner_id: &str,
    limits: &AdmissionLimits,
) -> CostBoundary {
    let owner = Owner::new(
        owner_id,
        OwnerKind::EndUser,
        basis_from_str(&limits.cost_basis),
    );
    build_boundary(
        authority,
        owner,
        end_user_lookup(owner_id),
        limits.daily_cost_limit.clone(),
        limits.weekly_cost_limit.clone(),
        limits.monthly_cost_limit.clone(),
        None,
    )
}
