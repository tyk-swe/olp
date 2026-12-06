pub mod aggregate_budgets;
pub mod attribution_budgets;
pub mod attribution_policy;
pub mod crud;
pub mod end_user_policy;
pub mod limit_templates;
pub mod members;
pub mod names;
mod org_routes;
pub mod orgs;
pub mod policies;
mod project_routes;
pub mod route_groups;
pub mod validation;

use std::sync::Arc;

use olp_access::{AccessServer, ManagementRouter, RouterError};

use crate::state::IdentityState;

pub use aggregate_budgets::{normalize_budget_policy, set_organization_budget};
pub use attribution_budgets::{ensure_attribution_budget_accounts, normalize_attribution_budgets};
pub use crud::{create_project_in_organization, create_project_row};
pub use limit_templates::{
    check_limit_templates, normalize_limit_templates, resolve_limit_template,
    validate_template_references,
};
pub use members::{ProjectMembershipItem, ProjectMembershipsResponse};
pub use names::{organization_name, read_organization_names, read_project_names};
pub use orgs::{
    LockedOrganization, OrganizationBudget, assign_organization, create_organization,
    lock_organization_by_name, lock_project_organization, organization_id_by_name,
    read_organization_budgets,
};
pub use policies::{
    Policies, PolicyImport, ProjectPolicies, apply_policies, imported_end_user_policy,
    policies_equal, read_policies, read_project_policies, write_policies,
};
pub use route_groups::{validate_route_groups_input, validate_route_references};
pub use validation::{
    NameInput, RawPolicyBody, RoleInput, decode_policy_patch, normalize_entity_name,
    validate_member_role, validate_organization_name, validate_project_name,
};

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let router = org_routes::register(router, state)?;
    project_routes::register(router, state)
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeMap;
    use std::error::Error;

    use olp_access::{AccessConfig, AccessServer, ManagementRouter};
    use olp_domain::attribution;
    use olp_domain::authority::{
        AdmissionLimits, AttributionBudgets, BudgetPolicy, EndUserPolicy, LimitTemplates,
        RouteGroups,
    };
    use olp_platform::egress::IdentityHttpClient;
    use olp_platform::secrets::{AuthKey, KeyRing};
    use sqlx::postgres::PgPoolOptions;

    use crate::state::{IdentityConfig, IdentityState};

    use super::*;

    const EXPECTED_ROUTES: [&str; 39] = [
        "GET /api/v1/organizations",
        "POST /api/v1/organizations",
        "GET /api/v1/organizations/{organization_id}",
        "PATCH /api/v1/organizations/{organization_id}",
        "GET /api/v1/organizations/{organization_id}/members",
        "PUT /api/v1/organizations/{organization_id}/members/{user_id}",
        "DELETE /api/v1/organizations/{organization_id}/members/{user_id}",
        "GET /api/v1/organizations/{organization_id}/budget",
        "PUT /api/v1/organizations/{organization_id}/budget",
        "GET /api/v1/organizations/{organization_id}/projects",
        "POST /api/v1/organizations/{organization_id}/projects",
        "GET /api/v1/organizations/{organization_id}/projects/{project_id}",
        "PATCH /api/v1/organizations/{organization_id}/projects/{project_id}",
        "GET /api/v1/organizations/{organization_id}/projects/{project_id}/members",
        "PUT /api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}",
        "DELETE /api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}",
        "GET /api/v1/projects",
        "POST /api/v1/projects",
        "GET /api/v1/project-memberships",
        "GET /api/v1/projects/{project_id}",
        "PATCH /api/v1/projects/{project_id}",
        "DELETE /api/v1/projects/{project_id}",
        "GET /api/v1/projects/{project_id}/members",
        "PUT /api/v1/projects/{project_id}/members/{user_id}",
        "DELETE /api/v1/projects/{project_id}/members/{user_id}",
        "GET /api/v1/projects/{project_id}/limit-templates",
        "PUT /api/v1/projects/{project_id}/limit-templates",
        "GET /api/v1/projects/{project_id}/route-groups",
        "PUT /api/v1/projects/{project_id}/route-groups",
        "GET /api/v1/projects/{project_id}/attribution-budgets",
        "PUT /api/v1/projects/{project_id}/attribution-budgets",
        "GET /api/v1/projects/{project_id}/budget",
        "PUT /api/v1/projects/{project_id}/budget",
        "GET /api/v1/budgets/installation",
        "PUT /api/v1/budgets/installation",
        "GET /api/v1/projects/{project_id}/attribution-policy",
        "PUT /api/v1/projects/{project_id}/attribution-policy",
        "GET /api/v1/projects/{project_id}/end-user-policy",
        "PUT /api/v1/projects/{project_id}/end-user-policy",
    ];

    #[tokio::test]
    async fn registers_all_39_organization_and_project_routes_against_openapi_contract()
    -> Result<(), Box<dyn Error>> {
        tokio::task::yield_now().await;
        let pool = PgPoolOptions::new().connect_lazy("postgres://olp:olp@127.0.0.1:5432/olp")?;
        let installation = uuid::Uuid::now_v7().to_string();
        let auth = Arc::new(AuthKey::new(&[7_u8; 32], installation.clone()));
        let keys = Arc::new(KeyRing::from_raw_keys(1, &[(1, [9_u8; 32])])?);
        let access = Arc::new(AccessServer::new(AccessConfig {
            pool,
            installation,
            origin: "https://console.example.com".to_owned(),
            auth,
            keys,
            egress: None,
            client_ip: None,
            consume_recent: None,
            limits_enforced: false,
            local_login_disabled: false,
        }));
        let http = IdentityHttpClient::new()?;
        let state = Arc::new(IdentityState::new(IdentityConfig::new(
            Arc::clone(&access),
            http,
        )));
        let router = ManagementRouter::new(access)?;
        let router = register(router, &state)?;

        for expected in EXPECTED_ROUTES {
            assert!(
                router.registered_patterns().contains(expected),
                "missing registered route: {expected}"
            );
        }
        assert_eq!(router.registered_patterns().len(), 40);
        Ok(())
    }

    #[test]
    fn validates_entity_names_and_member_roles() -> Result<(), Box<dyn Error>> {
        assert_eq!(validate_project_name("  Platform Core  ")?, "Platform Core");
        assert_eq!(validate_organization_name("Engineering")?, "Engineering");
        assert!(validate_project_name("   ").is_err());
        assert!(validate_project_name(&"a".repeat(101)).is_err());
        assert!(validate_project_name(&"a".repeat(100)).is_ok());

        assert!(validate_member_role("manager").is_ok());
        assert!(validate_member_role("viewer").is_ok());
        assert!(validate_member_role("owner").is_err());
        assert!(validate_member_role("").is_err());
        Ok(())
    }

    #[test]
    fn normalizes_and_resolves_limit_templates() -> Result<(), Box<dyn Error>> {
        let mut templates = LimitTemplates::new();
        templates.insert(
            "standard".to_owned(),
            AdmissionLimits {
                requests_per_minute: Some(100),
                tokens_per_minute: Some(50_000),
                daily_cost_limit: Some(" 25.50 ".to_owned()),
                cost_basis: "charge".to_owned(),
                ..AdmissionLimits::default()
            },
        );
        let normalized = normalize_limit_templates(&templates)?;
        assert_eq!(
            normalized["standard"].daily_cost_limit.as_deref(),
            Some("25.50")
        );

        let local = AdmissionLimits {
            requests_per_minute: Some(200),
            tokens_per_minute: Some(10_000),
            daily_cost_limit: Some("10.00".to_owned()),
            ..AdmissionLimits::default()
        };
        let resolved = resolve_limit_template(&normalized, Some("standard"), &local)?;
        assert_eq!(resolved.requests_per_minute, Some(100));
        assert_eq!(resolved.tokens_per_minute, Some(10_000));
        assert_eq!(resolved.daily_cost_limit.as_deref(), Some("10.00"));
        assert_eq!(resolved.cost_basis, "charge");

        assert!(resolve_limit_template(&normalized, Some("missing"), &local).is_err());
        assert_eq!(resolve_limit_template(&normalized, None, &local)?, local);

        let mut bad_slug = LimitTemplates::new();
        bad_slug.insert("Invalid Name".to_owned(), AdmissionLimits::default());
        assert!(normalize_limit_templates(&bad_slug).is_err());

        let too_many: LimitTemplates = (0..65)
            .map(|i| (format!("tmpl-{i}"), AdmissionLimits::default()))
            .collect();
        assert!(normalize_limit_templates(&too_many).is_err());
        Ok(())
    }

    #[test]
    fn validates_route_groups_and_attribution_budgets() -> Result<(), Box<dyn Error>> {
        assert!(validate_route_groups_input(None).is_err());
        let empty = RouteGroups::new();
        assert!(validate_route_groups_input(Some(&empty)).is_ok());

        let dup = BTreeMap::from([(
            "prod".to_owned(),
            vec!["chat".to_owned(), "chat".to_owned()],
        )]);
        assert!(validate_route_groups_input(Some(&dup)).is_err());

        let valid_budgets: AttributionBudgets = BTreeMap::from([(
            "team".to_owned(),
            BTreeMap::from([(
                "core".to_owned(),
                BudgetPolicy {
                    daily_cost_limit: Some(" 12.50 ".to_owned()),
                    ..BudgetPolicy::default()
                },
            )]),
        )]);
        let norm = normalize_attribution_budgets(&valid_budgets)?;
        assert_eq!(
            norm["team"]["core"].daily_cost_limit.as_deref(),
            Some("12.50")
        );

        let unlimited: AttributionBudgets = BTreeMap::from([(
            "team".to_owned(),
            BTreeMap::from([("core".to_owned(), BudgetPolicy::default())]),
        )]);
        assert!(normalize_attribution_budgets(&unlimited).is_err());

        let empty_values: AttributionBudgets =
            BTreeMap::from([("team".to_owned(), BTreeMap::new())]);
        assert!(normalize_attribution_budgets(&empty_values).is_err());

        let too_many_pairs: AttributionBudgets = BTreeMap::from([(
            "team".to_owned(),
            (0..65)
                .map(|i| {
                    (
                        format!("v{i}"),
                        BudgetPolicy {
                            monthly_cost_limit: Some("10".to_owned()),
                            ..BudgetPolicy::default()
                        },
                    )
                })
                .collect(),
        )]);
        assert!(normalize_attribution_budgets(&too_many_pairs).is_err());
        Ok(())
    }

    #[test]
    fn normalizes_budget_policy_and_strict_policy_decoding() -> Result<(), Box<dyn Error>> {
        assert_eq!(normalize_budget_policy(None)?, None);
        assert_eq!(
            normalize_budget_policy(Some(&BudgetPolicy::default()))?,
            None
        );
        let limited = BudgetPolicy {
            weekly_cost_limit: Some(" 42.00 ".to_owned()),
            cost_basis: "charge".to_owned(),
            ..BudgetPolicy::default()
        };
        let normalized = normalize_budget_policy(Some(&limited))?;
        assert_eq!(
            normalized
                .as_ref()
                .and_then(|p| p.weekly_cost_limit.as_deref()),
            Some("42.00")
        );
        assert_eq!(
            normalized.as_ref().map(|p| p.cost_basis.as_str()),
            Some("charge")
        );

        let missing: RawPolicyBody = serde_json::from_str("{}")?;
        let missing_err = decode_policy_patch::<validation::StrictBudgetPolicy, BudgetPolicy>(
            missing.policy,
            "bad",
        );
        assert!(matches!(missing_err, Err(ref p) if p.status == 422));

        let explicit_null: RawPolicyBody = serde_json::from_str(r#"{"policy":null}"#)?;
        assert_eq!(
            decode_policy_patch::<validation::StrictBudgetPolicy, BudgetPolicy>(
                explicit_null.policy,
                "bad",
            )?,
            None
        );

        let unknown_field: RawPolicyBody = serde_json::from_str(r#"{"policy":{"unknown_key":1}}"#)?;
        assert!(
            decode_policy_patch::<validation::StrictBudgetPolicy, BudgetPolicy>(
                unknown_field.policy,
                "bad",
            )
            .is_err()
        );

        let valid_attr: RawPolicyBody = serde_json::from_str(
            r#"{"policy":{"required_attribution_keys":["team"],"attribution_defaults":{"env":"prod"}}}"#,
        )?;
        let parsed_attr = decode_policy_patch::<
            validation::StrictAttributionPolicy,
            attribution::Policy,
        >(valid_attr.policy, "bad")?;
        assert_eq!(
            parsed_attr
                .as_ref()
                .map(|p| p.required_attribution_keys.as_slice()),
            Some(["team".to_owned()].as_slice())
        );
        assert_eq!(
            parsed_attr
                .as_ref()
                .and_then(|p| p.attribution_defaults.get("env"))
                .map(String::as_str),
            Some("prod")
        );
        Ok(())
    }

    #[test]
    fn imported_end_user_policy_preserves_overrides_and_blocked() {
        let digest = "a".repeat(64);
        let existing = EndUserPolicy {
            limit_template: Some("old".to_owned()),
            defaults: AdmissionLimits::default(),
            overrides: BTreeMap::from([(
                digest.clone(),
                AdmissionLimits {
                    requests_per_minute: Some(10),
                    ..AdmissionLimits::default()
                },
            )]),
            blocked: vec![digest.clone()],
        };
        assert_eq!(imported_end_user_policy(None, None, None), None);
        let preserved = imported_end_user_policy(Some(&existing), None, Some("new"));
        assert!(matches!(
            preserved,
            Some(ref p)
                if p.limit_template.as_deref() == Some("new")
                    && p.blocked == vec![digest]
                    && p.overrides.len() == 1
        ));
    }
}
