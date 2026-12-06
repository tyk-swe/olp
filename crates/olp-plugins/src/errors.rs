use std::time::Duration;

use olp_domain::problem::Problem;
use thiserror::Error;

use crate::abi::{ABI_VERSION, AbiError};

pub const CODE_MODULE_INVALID: &str = "plugin_module_invalid";
pub const CODE_ABI_UNSUPPORTED: &str = "plugin_abi_unsupported";
pub const CODE_MANIFEST_INVALID: &str = "plugin_manifest_invalid";
pub const CODE_DIALECT_UNKNOWN: &str = "plugin_dialect_unknown";
pub const CODE_TIMED_OUT: &str = "plugin_timed_out";
pub const CODE_FAILED: &str = "plugin_failed";
pub const CODE_NOT_INSTALLED: &str = "plugin_not_installed";
pub const CODE_NOT_APPROVED: &str = "plugin_not_approved";
pub const CODE_PROFILE_UNKNOWN: &str = "plugin_profile_unknown";
pub const CODE_PINNED: &str = "plugin_pinned";

#[derive(Debug, Error)]
pub enum PluginError {
    #[error("{0}")]
    Problem(#[from] Problem),
    #[error("{0}")]
    Abi(#[from] AbiError),
    #[error("the request was not sent: {0}")]
    NotSent(String),
    #[error("the plugin runtime is closed")]
    RuntimeClosed,
    #[error("plugin index error: {0}")]
    Index(String),
    #[error("plugin runtime error: {0}")]
    Runtime(String),
}

impl PluginError {
    pub fn refuse(code: &'static str, detail: impl Into<String>) -> Self {
        Self::Problem(Problem::fail(422, code, detail.into()))
    }

    pub fn refuse_field(
        code: &'static str,
        field: impl Into<String>,
        detail: impl Into<String>,
    ) -> Self {
        Self::Problem(Problem {
            status: 422,
            code: std::borrow::Cow::Borrowed(code),
            detail: std::borrow::Cow::Owned(detail.into()),
            field: Some(std::borrow::Cow::Owned(field.into())),
        })
    }

    pub fn unsupported_abi(version: i32) -> Self {
        Self::refuse(
            CODE_ABI_UNSUPPORTED,
            format!(
                "The module was built for plugin ABI {version}; this OLP runs ABI {ABI_VERSION}."
            ),
        )
    }

    pub fn timed_out(limit: Duration) -> Self {
        Self::refuse(
            CODE_TIMED_OUT,
            format!(
                "The plugin exceeded its {}ms time limit.",
                limit.as_millis()
            ),
        )
    }

    pub fn problem_code(&self) -> Option<&str> {
        match self {
            Self::Problem(problem) => Some(problem.code.as_ref()),
            _ => None,
        }
    }

    pub const fn is_reported(&self) -> bool {
        matches!(self, Self::Problem(_) | Self::Abi(_))
    }
}
