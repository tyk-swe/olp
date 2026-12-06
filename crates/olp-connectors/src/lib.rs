pub mod addressing;
pub mod auth;
pub mod capability;
pub mod catalog;
pub mod cloud;
pub mod config;
pub mod contracts;
pub mod hosting;
pub mod invoke;
pub mod kind;
pub mod probe;
pub mod profile;
pub mod validate;

pub use addressing::default_profile_endpoint;
pub use auth::{Authenticator, EgressPluginTransport};
pub use capability::supports;
pub use catalog::{
    Catalog, CatalogError, Model as CatalogModel, Price as CatalogPrice, SignedCatalog,
    Vendor as CatalogVendor,
};
pub use cloud::{CloudAuthError, CloudCredential, CloudEndpoints, CloudSource};
pub use config::{
    ConnectorConfig, DefaultProvenance, DefaultSet, ModelBinding, PluginBinding, generation_family,
};
pub use contracts::duplex::{
    BEDROCK_REALTIME, DUPLEX_PROFILES, DuplexConfig, DuplexProfile, DuplexSetup, DuplexTemplate,
    DuplexTransport, VERTEX_REALTIME, XAI_REALTIME, is_duplex_profile, lookup_duplex,
};
pub use contracts::interaction::{
    InteractionConfig, InteractionContext, InteractionPlan, InteractionTemplate, NATIVE_IDENTITY,
    QUALIFIED_INTERACTION,
};
pub use contracts::media::{BoundMedia, MediaConfig, MediaInput, MediaPart, MediaTemplate};
pub use contracts::unary::{UnaryConfig, UnaryContext, UnaryPlan, UnaryResult, UnaryTemplate};
pub use hosting::{
    AZURE_AI_SCOPE, AZURE_SEARCH_SCOPE, AZURE_STORAGE_SCOPE, COGNITIVE_SERVICES_SCOPE,
    GOOGLE_CLOUD_SCOPE, HostingTraits, WATSONX_DEFAULT_VERSION, bedrock_endpoint,
    bedrock_model_arn, default_endpoint, hosting_traits, polly_endpoint, sagemaker_endpoint,
    watsonx_endpoint,
};
pub use invoke::{
    DEFAULT_INVOKE_TIMEOUT, DEFAULT_MAX_RESPONSE_BYTES, InvokeError, InvokeRequest, InvokeResponse,
    Invoker,
};
pub use kind::{AuthMode, ConnectorKind, ParseAuthModeError, ParseConnectorKindError};
pub use probe::{
    PROBE_BODY_LIMIT, PROBE_CONCURRENCY, PROBE_TIMEOUT, ProbeFailure, ProbeOutcome, ProbeReason,
    ProbeTarget, Prober,
};
pub use profile::{
    ANTHROPIC_MESSAGES_REVISION, BEDROCK_BATCH_PROFILE, PROFILE_REVISION, PluginMeta, Profile,
    VERTEX_BATCH_PROFILE, lookup_profile, profiles,
};
pub use validate::model_valid;
