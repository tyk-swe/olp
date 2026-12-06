use std::collections::BTreeMap;
use std::fs;
use std::path::PathBuf;

use olp_access::{
    MachinePrincipalInit, Operation, Principal, PrincipalKind, ProjectAccess, User,
    contract_requirements, parse_requirements, valid_role,
};
use olp_domain::authority::{Authority, KeyPolicy};
use serde::Deserialize;

#[derive(Deserialize)]
struct AuthorizationGolden {
    archetypes: Vec<AuthorizationArchetype>,
    routes: BTreeMap<String, String>,
}

#[derive(Deserialize)]
struct AuthorizationArchetype {
    name: String,
    #[serde(default)]
    kind: String,
    #[serde(default)]
    role: String,
    #[serde(default)]
    creator_role: String,
    #[serde(default)]
    global: bool,
    #[serde(default)]
    scopes: Vec<String>,
    #[serde(default)]
    operations: Vec<String>,
}

impl AuthorizationArchetype {
    fn to_principal(&self) -> Principal {
        let Some(kind) = PrincipalKind::parse(&self.kind) else {
            panic!("unknown archetype kind {:?}", self.kind);
        };
        match kind {
            PrincipalKind::Anonymous => Principal::anonymous(),
            PrincipalKind::Key => Principal::from_key(Authority {
                policy: KeyPolicy {
                    scopes: self.scopes.clone(),
                    ..KeyPolicy::default()
                },
                ..Authority::default()
            }),
            PrincipalKind::User => Principal::from_user(
                User {
                    role: self.role.clone(),
                    ..User::default()
                },
                String::new(),
                String::new(),
                self.global,
                BTreeMap::new(),
                BTreeMap::new(),
            ),
            PrincipalKind::Machine => {
                let ops: Vec<Operation> = self
                    .scopes
                    .iter()
                    .map(|name| match Operation::parse(name) {
                        Some(op) => op,
                        None => panic!("unknown token scope {name:?}"),
                    })
                    .collect();
                Principal::from_machine(MachinePrincipalInit {
                    all_projects: self.global,
                    scopes: ops,
                    creator_role: self.creator_role.clone(),
                    ..MachinePrincipalInit::default()
                })
            }
        }
    }
}

fn load_golden() -> AuthorizationGolden {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../internal/access/testdata/authorization.golden.json");
    let raw = match fs::read_to_string(&path) {
        Ok(content) => content,
        Err(err) => panic!("failed to read {}: {err}", path.display()),
    };
    match serde_json::from_str(&raw) {
        Ok(parsed) => parsed,
        Err(err) => panic!("failed to parse golden JSON: {err}"),
    }
}

#[test]
fn management_authorization_golden_matrix_matches_100_percent() {
    let golden = load_golden();
    let requirements = match contract_requirements() {
        Ok(reqs) => reqs,
        Err(err) => panic!("contract requirements failed: {err}"),
    };

    assert_eq!(golden.archetypes.len(), 14);
    assert_eq!(requirements.len(), golden.routes.len());

    for archetype in &golden.archetypes {
        if !archetype.operations.is_empty() {
            let principal = archetype.to_principal();
            let actual: Vec<&str> = principal
                .operations()
                .into_iter()
                .map(Operation::as_str)
                .collect();
            let expected: Vec<&str> = archetype.operations.iter().map(String::as_str).collect();
            assert_eq!(
                actual, expected,
                "archetype {:?} operations mismatch",
                archetype.name
            );
        }
    }

    for pattern in golden.routes.keys() {
        assert!(
            requirements.contains_key(pattern),
            "{pattern} exists in golden but is absent from contract"
        );
    }

    for (pattern, req) in requirements {
        let Some(expected) = golden.routes.get(pattern) else {
            panic!("{pattern} has no authorization golden entry");
        };
        assert_eq!(
            expected.len(),
            golden.archetypes.len(),
            "{pattern} golden length mismatch"
        );
        for (idx, archetype) in golden.archetypes.iter().enumerate() {
            let marker = expected.as_bytes()[idx];
            assert!(
                marker == b'Y' || marker == b'-',
                "{pattern}: invalid admission marker {}",
                char::from(marker)
            );
            let principal = archetype.to_principal();
            let admitted = req.public || req.admits(&principal).is_ok();
            assert_eq!(
                admitted,
                marker == b'Y',
                "{pattern}: archetype {:?} admitted={admitted}, golden={}",
                archetype.name,
                char::from(marker)
            );
        }
    }
}

#[test]
fn operator_views_require_read_scope_and_credential_imports_match_golden() {
    let golden = load_golden();
    let requirements = match contract_requirements() {
        Ok(reqs) => reqs,
        Err(err) => panic!("contract requirements failed: {err}"),
    };
    let caller = Principal::from_machine(MachinePrincipalInit {
        all_projects: true,
        scopes: vec![Operation::Configure],
        creator_role: "owner".to_owned(),
        ..MachinePrincipalInit::default()
    });
    for pattern in [
        "GET /api/v1/a2a-tasks",
        "GET /api/v1/a2a-tasks/{task_id}",
        "GET /api/v1/agent-delegations",
        "GET /api/v1/agent-runs",
        "GET /api/v1/agent-runs/{run_id}",
        "GET /api/v1/agent-runs/{run_id}/spans",
    ] {
        let Some(req) = requirements.get(pattern) else {
            panic!("missing route {pattern}");
        };
        assert!(!req.public && req.admits(&caller).is_err());
    }

    for pattern in [
        "POST /api/v1/providers/{provider_id}/codex-import",
        "POST /api/v1/providers/{provider_id}/claude-import",
        "POST /api/v1/providers/{provider_id}/antigravity-import",
    ] {
        let Some(row) = golden.routes.get(pattern) else {
            panic!("missing golden row {pattern}");
        };
        let Some(req) = requirements.get(pattern) else {
            panic!("missing requirement {pattern}");
        };
        for (idx, archetype) in golden.archetypes.iter().enumerate() {
            let principal = archetype.to_principal();
            let admitted = req.admits(&principal).is_ok();
            assert_eq!(admitted, row.as_bytes()[idx] == b'Y');
        }
    }
}

fn scoped_user(
    role: &str,
    all_projects: bool,
    projects: &[(&str, &str)],
    orgs: &[(&str, &str)],
) -> Principal {
    Principal::from_user(
        User {
            role: role.to_owned(),
            ..User::default()
        },
        String::new(),
        String::new(),
        all_projects,
        projects
            .iter()
            .map(|(k, v)| ((*k).to_owned(), (*v).to_owned()))
            .collect(),
        orgs.iter()
            .map(|(k, v)| ((*k).to_owned(), (*v).to_owned()))
            .collect(),
    )
}

#[test]
fn project_scope_hides_foreign_resources_as_404_and_forbids_viewer_writes() {
    let project = "123e4567-e89b-12d3-a456-426614174000";
    let other = "123e4567-e89b-12d3-a456-426614174001";
    let viewer = scoped_user("developer", false, &[(project, "viewer")], &[]);
    let manager = scoped_user("developer", false, &[(project, "manager")], &[]);
    let global = scoped_user("owner", true, &[], &[]);

    assert!(
        viewer
            .require_project(Some(project), ProjectAccess::View)
            .is_ok()
    );
    assert_eq!(
        viewer
            .require_project(Some(project), ProjectAccess::Change)
            .err()
            .map(|p| p.status),
        Some(403)
    );
    assert!(
        manager
            .require_project(Some(project), ProjectAccess::Change)
            .is_ok()
    );
    assert_eq!(
        manager
            .require_project(Some(other), ProjectAccess::View)
            .err()
            .map(|p| p.status),
        Some(404)
    );
    assert_eq!(
        viewer
            .require_project(None, ProjectAccess::View)
            .err()
            .map(|p| p.status),
        Some(404)
    );
    assert!(
        global
            .require_project(Some(other), ProjectAccess::Change)
            .is_ok()
    );
    assert!(global.require_project(None, ProjectAccess::Change).is_ok());
}

#[test]
fn project_filter_and_organization_scope_match_contract() {
    let project = "123e4567-e89b-12d3-a456-426614174000";
    let other = "123e4567-e89b-12d3-a456-426614174001";
    let viewer = scoped_user(
        "developer",
        false,
        &[(project, "viewer")],
        &[
            ("org-e", "viewer"),
            ("org-b", "manager"),
            ("org-a", "manager"),
        ],
    );
    let global = scoped_user("owner", true, &[], &[]);

    assert_eq!(viewer.project_filter(None).ok(), Some(None));
    assert_eq!(
        viewer.project_filter(Some(project)).ok(),
        Some(Some(project.to_owned()))
    );
    assert_eq!(
        viewer.project_filter(Some(other)).err().map(|p| p.status),
        Some(404)
    );
    assert_eq!(
        global
            .project_filter(Some("123E4567-E89B-12D3-A456-426614174000"))
            .err()
            .map(|p| p.status),
        Some(422)
    );
    assert_eq!(
        global
            .project_filter(Some("00000000-0000-0000-0000-000000000000"))
            .err()
            .map(|p| p.status),
        Some(422)
    );

    assert_eq!(viewer.organization_ids(), vec!["org-a", "org-b", "org-e"]);
    assert!(
        viewer
            .require_organization("org-a", ProjectAccess::Change)
            .is_ok()
    );
    assert_eq!(
        viewer
            .require_organization("org-e", ProjectAccess::Change)
            .err()
            .map(|p| p.status),
        Some(403)
    );
    assert_eq!(
        viewer
            .require_organization("org-missing", ProjectAccess::View)
            .err()
            .map(|p| p.status),
        Some(404)
    );
    assert!(
        global
            .require_organization("org-missing", ProjectAccess::Change)
            .is_ok()
    );

    assert!(valid_role("owner"));
    assert!(valid_role("viewer"));
    assert!(!valid_role("superuser"));
    assert_eq!(Operation::ALL.len(), 15);
    assert_eq!(Operation::token_scopes().len(), 10);
}

#[test]
fn contract_parser_rejects_malformed_security_declarations() {
    let cases = [
        r#"{"paths":{"/api/v1/x":{"get":{}}}}"#,
        r#"{"paths":{"/api/v1/x":{"get":{"security":[{"sessionCookie":["read"],"csrfToken":[]}]}}}}"#,
        r#"{"paths":{"/api/v1/x":{"post":{"security":[{"sessionCookie":["configure"]}]}}}}"#,
        r#"{"paths":{"/api/v1/x":{"post":{"security":[{"managementToken":["self"]}]}}}}"#,
        r#"{"paths":{"/api/v1/x":{"get":{"security":[{"sessionCookie":["access"]}]}}}}"#,
        r#"{"paths":{"/api/v1/x":{"get":{"security":[{"apiKeyBearer":["models_read"]}]}}}}"#,
        r#"{"paths":{"/api/v1/catalog":{"post":{"security":[{"apiKeyBearer":["models_read"]}]}}}}"#,
        r#"{"paths":{"/api/v1/x":{"get":{"security":[{"unknownScheme":["read"]}]}}}}"#,
        r#"{"paths":{"/api/v1/x":{"get":{"security":[{"sessionCookie":["installation"]}]}}}}"#,
    ];
    for doc in cases {
        assert!(
            parse_requirements(doc.as_bytes()).is_err(),
            "expected contract error for: {doc}"
        );
    }
}
