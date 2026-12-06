use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::authority::Authority;
use olp_domain::ids;
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};

use super::policy::{Operation, check_role_and_scope};

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum PrincipalKind {
    #[default]
    Anonymous,
    User,
    Machine,
    Key,
}

impl PrincipalKind {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Anonymous => "",
            Self::User => "user",
            Self::Machine => "machine",
            Self::Key => "key",
        }
    }

    pub fn parse(value: &str) -> Option<Self> {
        match value {
            "" => Some(Self::Anonymous),
            "user" => Some(Self::User),
            "machine" => Some(Self::Machine),
            "key" => Some(Self::Key),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum ProjectAccess {
    View,
    Change,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct User {
    pub id: String,
    pub email: String,
    pub display_name: String,
    pub role: String,
    pub active: bool,
    pub access_scope: String,
    pub etag: String,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

impl User {
    pub const COLUMNS: &str = "u.id::text,u.email,u.display_name,u.role,u.active,u.access_scope,u.etag::text,u.created_at,u.updated_at";
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct MachinePrincipalInit {
    pub id: String,
    pub display_name: String,
    pub creator: String,
    pub all_projects: bool,
    pub projects: BTreeMap<String, String>,
    pub organizations: BTreeMap<String, String>,
    pub scopes: Vec<Operation>,
    pub creator_role: String,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Principal {
    pub user: User,
    pub kind: PrincipalKind,
    pub key_authority: Option<Authority>,
    pub creator: String,
    pub all_projects: bool,
    pub projects: BTreeMap<String, String>,
    pub organizations: BTreeMap<String, String>,
    pub session_id: String,
    pub token: String,
    scopes: u32,
    creator_role: String,
}

impl Principal {
    pub fn anonymous() -> Self {
        Self::default()
    }

    pub fn from_user(
        user: User,
        session_id: String,
        token: String,
        all_projects: bool,
        projects: BTreeMap<String, String>,
        organizations: BTreeMap<String, String>,
    ) -> Self {
        Self {
            user,
            kind: PrincipalKind::User,
            key_authority: None,
            creator: String::new(),
            all_projects,
            projects,
            organizations,
            session_id,
            token,
            scopes: 0,
            creator_role: String::new(),
        }
    }

    pub fn from_machine(init: MachinePrincipalInit) -> Self {
        let access_scope = if init.all_projects {
            "global"
        } else {
            "assigned"
        };
        Self {
            user: User {
                id: init.id,
                display_name: init.display_name,
                access_scope: access_scope.to_owned(),
                ..User::default()
            },
            kind: PrincipalKind::Machine,
            key_authority: None,
            creator: init.creator,
            all_projects: init.all_projects,
            projects: init.projects,
            organizations: init.organizations,
            session_id: String::new(),
            token: String::new(),
            scopes: 0,
            creator_role: String::new(),
        }
        .with_delegated(&init.scopes, init.creator_role)
    }

    pub fn from_key(authority: Authority) -> Self {
        Self {
            kind: PrincipalKind::Key,
            key_authority: Some(authority),
            ..Self::default()
        }
    }

    pub fn with_delegated(mut self, scopes: &[Operation], creator_role: impl Into<String>) -> Self {
        self.creator_role = creator_role.into();
        self.scopes = scopes.iter().fold(0_u32, |mask, op| mask | op.bit());
        self
    }

    pub fn authorize(&self, op: Operation) -> Result<(), Problem> {
        match self.kind {
            PrincipalKind::Anonymous => Err(Problem::forbidden()),
            PrincipalKind::Key => {
                let allowed = op == Operation::Read
                    && self.key_authority.as_ref().is_some_and(|authority| {
                        authority
                            .policy
                            .scopes
                            .iter()
                            .any(|scope| scope == "models_read")
                    });
                if allowed {
                    Ok(())
                } else {
                    Err(Problem::forbidden())
                }
            }
            PrincipalKind::Machine => {
                let policy = op.rule();
                if !policy.delegable || (self.scopes & op.bit()) == 0 {
                    return Err(Problem::forbidden());
                }
                check_role_and_scope(policy, &self.creator_role, self.all_projects)
            }
            PrincipalKind::User => {
                check_role_and_scope(op.rule(), &self.user.role, self.all_projects)
            }
        }
    }

    pub fn operations(&self) -> Vec<Operation> {
        Operation::ALL
            .into_iter()
            .filter(|&op| self.authorize(op).is_ok())
            .collect()
    }

    pub fn user_id(&self) -> &str {
        if self.kind == PrincipalKind::Machine {
            &self.creator
        } else {
            &self.user.id
        }
    }

    pub fn actor(&self) -> Actor {
        if self.kind == PrincipalKind::Machine {
            Actor::Token(self.user.id.clone())
        } else {
            Actor::User(self.user.id.clone())
        }
    }

    pub fn require_project(
        &self,
        project_id: Option<&str>,
        access: ProjectAccess,
    ) -> Result<(), Problem> {
        if self.all_projects {
            return Ok(());
        }
        let Some(project_id) = project_id else {
            return Err(Problem::not_found());
        };
        let Some(role) = self.projects.get(project_id) else {
            return Err(Problem::not_found());
        };
        if access == ProjectAccess::Change && role != "manager" {
            return Err(Problem::forbidden());
        }
        Ok(())
    }

    pub fn project_filter(&self, project_id: Option<&str>) -> Result<Option<String>, Problem> {
        let Some(raw) = project_id.filter(|s| !s.is_empty()) else {
            return Ok(None);
        };
        if !ids::valid(raw) {
            return Err(Problem::invalid(
                "project_id",
                "Use a canonical project UUID.",
            ));
        }
        self.require_project(Some(raw), ProjectAccess::View)?;
        Ok(Some(raw.to_owned()))
    }

    pub fn project_ids(&self) -> Vec<String> {
        self.projects.keys().cloned().collect()
    }

    pub fn require_organization(&self, org_id: &str, access: ProjectAccess) -> Result<(), Problem> {
        if self.all_projects
            && (access == ProjectAccess::View || self.authorize(Operation::Access).is_ok())
        {
            return Ok(());
        }
        let Some(role) = self.organizations.get(org_id) else {
            return Err(Problem::not_found());
        };
        if access == ProjectAccess::Change && role != "manager" {
            return Err(Problem::forbidden());
        }
        Ok(())
    }

    pub fn organization_ids(&self) -> Vec<String> {
        self.organizations.keys().cloned().collect()
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub enum Actor {
    #[default]
    System,
    User(String),
    Token(String),
}

impl Actor {
    pub fn user(id: impl Into<String>) -> Self {
        Self::User(id.into())
    }

    pub fn token(id: impl Into<String>) -> Self {
        Self::Token(id.into())
    }

    pub fn subject(&self) -> (Option<&str>, Option<&str>) {
        match self {
            Self::System => (None, None),
            Self::User(id) => (non_empty(id), None),
            Self::Token(id) => (None, non_empty(id)),
        }
    }
}

fn non_empty(value: &str) -> Option<&str> {
    if value.is_empty() { None } else { Some(value) }
}
