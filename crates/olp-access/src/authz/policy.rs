use std::fmt;

use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Role {
    Owner,
    Operator,
    Developer,
    Viewer,
}

impl Role {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Owner => "owner",
            Self::Operator => "operator",
            Self::Developer => "developer",
            Self::Viewer => "viewer",
        }
    }

    pub fn parse(value: &str) -> Option<Self> {
        match value {
            "owner" => Some(Self::Owner),
            "operator" => Some(Self::Operator),
            "developer" => Some(Self::Developer),
            "viewer" => Some(Self::Viewer),
            _ => None,
        }
    }

    pub(crate) const fn bit(self) -> u8 {
        match self {
            Self::Owner => 1 << 0,
            Self::Operator => 1 << 1,
            Self::Developer => 1 << 2,
            Self::Viewer => 1 << 3,
        }
    }
}

impl fmt::Display for Role {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

pub fn valid_role(role: &str) -> bool {
    Role::parse(role).is_some()
}

const ROLE_OWNER: u8 = Role::Owner.bit();
const ROLE_OPERATOR: u8 = Role::Operator.bit();
const ROLE_DEVELOPER: u8 = Role::Developer.bit();
const ROLE_VIEWER: u8 = Role::Viewer.bit();
const ROLE_EVERYONE: u8 = ROLE_OWNER | ROLE_OPERATOR | ROLE_DEVELOPER | ROLE_VIEWER;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Operation {
    Read,
    Usage,
    Keys,
    Playground,
    Configure,
    Settings,
    AccessRead,
    Access,
    #[serde(rename = "self")]
    SelfOp,
    ManageSessions,
    ManageTokens,
    ManageProjects,
    LocalLogin,
    ManagePlugins,
    ManageOrganization,
}

#[derive(Clone, Copy)]
pub(crate) struct Rule {
    pub name: &'static str,
    pub roles: u8,
    pub installation: bool,
    pub delegable: bool,
}

impl Operation {
    pub const ALL: [Self; 15] = [
        Self::Read,
        Self::Usage,
        Self::Keys,
        Self::Playground,
        Self::Configure,
        Self::Settings,
        Self::AccessRead,
        Self::Access,
        Self::SelfOp,
        Self::ManageSessions,
        Self::ManageTokens,
        Self::ManageProjects,
        Self::LocalLogin,
        Self::ManagePlugins,
        Self::ManageOrganization,
    ];

    pub(crate) const fn rule(self) -> Rule {
        match self {
            Self::Read => Rule {
                name: "read",
                roles: ROLE_EVERYONE,
                installation: false,
                delegable: true,
            },
            Self::Usage => Rule {
                name: "usage",
                roles: ROLE_EVERYONE,
                installation: false,
                delegable: true,
            },
            Self::Keys => Rule {
                name: "keys",
                roles: ROLE_OWNER | ROLE_OPERATOR | ROLE_DEVELOPER,
                installation: false,
                delegable: true,
            },
            Self::Playground => Rule {
                name: "playground",
                roles: ROLE_OWNER | ROLE_OPERATOR | ROLE_DEVELOPER,
                installation: false,
                delegable: true,
            },
            Self::Configure => Rule {
                name: "configure",
                roles: ROLE_OWNER | ROLE_OPERATOR,
                installation: false,
                delegable: true,
            },
            Self::Settings => Rule {
                name: "settings",
                roles: ROLE_OWNER | ROLE_OPERATOR,
                installation: true,
                delegable: true,
            },
            Self::AccessRead => Rule {
                name: "access_read",
                roles: ROLE_OWNER | ROLE_OPERATOR,
                installation: true,
                delegable: true,
            },
            Self::Access => Rule {
                name: "access",
                roles: ROLE_OWNER,
                installation: true,
                delegable: true,
            },
            Self::SelfOp => Rule {
                name: "self",
                roles: ROLE_EVERYONE,
                installation: false,
                delegable: false,
            },
            Self::ManageSessions => Rule {
                name: "manage_sessions",
                roles: ROLE_OWNER,
                installation: true,
                delegable: false,
            },
            Self::ManageTokens => Rule {
                name: "manage_tokens",
                roles: ROLE_OWNER,
                installation: true,
                delegable: false,
            },
            Self::ManageProjects => Rule {
                name: "manage_projects",
                roles: ROLE_OWNER,
                installation: true,
                delegable: true,
            },
            Self::LocalLogin => Rule {
                name: "local_login",
                roles: ROLE_OWNER,
                installation: true,
                delegable: false,
            },
            Self::ManagePlugins => Rule {
                name: "manage_plugins",
                roles: ROLE_OWNER,
                installation: true,
                delegable: false,
            },
            Self::ManageOrganization => Rule {
                name: "manage_organization",
                roles: ROLE_OWNER | ROLE_OPERATOR | ROLE_DEVELOPER,
                installation: false,
                delegable: true,
            },
        }
    }

    pub(crate) const fn bit(self) -> u32 {
        1_u32 << (self as u32)
    }

    pub const fn as_str(self) -> &'static str {
        self.rule().name
    }

    pub const fn is_delegable(self) -> bool {
        self.rule().delegable
    }

    pub const fn is_installation_wide(self) -> bool {
        self.rule().installation
    }

    pub fn parse(name: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|op| op.as_str() == name)
    }

    pub fn token_scopes() -> Vec<Self> {
        Self::ALL
            .into_iter()
            .filter(|op| op.is_delegable())
            .collect()
    }
}

impl fmt::Display for Operation {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

pub(crate) fn check_role_and_scope(
    policy: Rule,
    role_name: &str,
    all_projects: bool,
) -> Result<(), Problem> {
    let Some(role) = Role::parse(role_name) else {
        return Err(Problem::forbidden());
    };
    if (policy.roles & role.bit()) == 0 || (policy.installation && !all_projects) {
        return Err(Problem::forbidden());
    }
    Ok(())
}
