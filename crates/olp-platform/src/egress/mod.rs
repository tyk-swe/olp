mod client;
mod credentials;
mod identity;
mod ordered;
mod policy;
mod redact;
mod scoped_pool;
mod tls;

pub use client::{
    ConnectionOptions, ConnectionSecret, EgressClient, FingerprintConfig,
    validate_connection_secret,
};
pub use credentials::{SIGNATURE_HEADER, apply_credential_headers, sign_body};
pub use identity::{
    IDENTITY_MAX_RESPONSE_BYTES, IDENTITY_TOTAL_TIMEOUT, IdentityHttpClient, check_identity_url,
};
pub use ordered::OrderedHttp1Client;
pub use policy::{DnsLookup, EgressError, PinnedResolver, Policy, SystemDnsLookup, is_blocked};
pub use redact::{Sensitive, redact_headers, redact_url_query};
pub use scoped_pool::{ScopedTransportPool, validate_scope_key};
pub use tls::{TlsProfile, build_rustls_config};
