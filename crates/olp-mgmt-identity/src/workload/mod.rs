pub mod api;
pub mod cache;
pub mod config;
pub mod jwk;
pub mod verify;

use std::sync::Arc;

use olp_access::{AccessServer, ManagementRouter, RouterError};

use crate::state::IdentityState;

pub use api::{
    StoredWorkloadIssuer, find_workload_issuer, lock_workload_issuer,
    read_workload_issuer_documents, store_workload_issuer, validate_workload_bindings,
};
pub use cache::{JwksCache, fetch};
pub use config::{
    Config, MAX_TOKEN_BYTES, Mapping, SUPPORTED_ALGORITHMS, WorkloadError, claim_pointer,
    consumer_scopes, supported_algorithms, unique_strings, validate_workload_config,
    workload_policy,
};
pub use jwk::{KeyFamily, ParsedJwk, parse_keys};
pub use verify::{Identity, Token, UserAssertion};

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    api::register(router, state)
}
