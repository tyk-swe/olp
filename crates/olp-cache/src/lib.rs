pub mod encode;
pub mod policy;
pub mod remote;
pub mod search;
pub mod service;
pub mod store;
pub mod types;
pub mod vector;

pub use encode::encode_document;
pub use policy::{
    CacheBypassReason, CacheEligibility, CacheEligibilityInput, CacheResult, ResponseStorability,
    SemanticInput, cache_retention_requested, contains_cache_reference, evaluate_eligibility,
    frame_fits_max_entry, is_storable_response, non_single_candidate, prompt_cache_key,
    resolve_scope, response_headers, semantic_input, sha256_hex,
};
pub use remote::{
    CacheCommander, CacheError, CmdArg, CoordinationCacheClient, Remote, parse_server_run_id,
};
pub use service::{CacheService, LookupOutcome, exact_lookup};
pub use store::{
    Clock, Entry, LOOKUP_SCRIPT, MAX_SEALED_BYTES, PUT_SCRIPT, Space, Store, Ticket, system_clock,
};
pub use vector::{
    MAX_VECTOR_DIMENSIONS, encode_vector_le, similarity_from_cosine_distance, validate_vector,
};
