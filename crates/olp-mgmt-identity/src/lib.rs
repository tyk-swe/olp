pub mod budgets;
pub mod consumer;
pub mod expiry;
pub mod federated;
pub mod invitations;
pub mod keys;
pub mod mfa;
pub mod oidc;
pub mod projects;
pub mod provisioning;
pub mod recovery;
pub mod saml;
pub mod scim;
pub mod sessions;
pub mod settings;
pub mod setup;
pub mod shared;
pub mod state;
pub mod tokens;
pub mod users;
pub mod validation;
pub mod workload;

use std::sync::Arc;

use olp_access::{AccessServer, ManagementRouter, RouterError};

pub use expiry::{
    purge_expired_invitations, purge_expired_mfa_challenges, purge_expired_oidc_flows,
    purge_expired_recent_auth, purge_expired_saml_assertion_replays, purge_expired_saml_flows,
    purge_expired_sessions,
};
pub use keys::{OverlapRecorder, expire_key_overlaps};
pub use recovery::{RecoveryError, RecoveryResult, recover_password};
pub use sessions::consume_recent;
pub use settings::seed_defaults;
pub use shared::ensure_usable_owner;
pub use state::{BootstrapProvider, IdentityConfig, IdentityState, PublishRuntimeFn};

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let router = setup::register(router, state)?;
    let router = sessions::register(router, state)?;
    let router = users::register(router, state)?;
    let router = mfa::register(router, state)?;
    let router = invitations::register(router, state)?;
    let router = tokens::register(router, state)?;
    let router = provisioning::register(router, state)?;
    let router = oidc::register(router, state)?;
    let router = saml::register(router, state)?;
    let router = scim::register(router, state)?;
    let router = keys::register(router, state)?;
    let router = workload::register(router, state)?;
    let router = projects::register(router, state)?;
    let router = budgets::register(router, state)?;
    settings::register(router, state)
}
