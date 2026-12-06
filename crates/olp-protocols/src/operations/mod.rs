use std::collections::{BTreeMap, HashMap};
use std::fmt;
use std::sync::{Arc, OnceLock};

use olp_domain::oif::{
    Change, Document, Identity, Incompatibility, OifError, OifResult, Provenance, Request, Value,
};
use regex::Regex;
use thiserror::Error;

pub mod classification;
pub mod decision;
pub mod embeddings;
pub mod ocr;
pub mod registry;
pub mod rerank;
pub mod search;
pub mod tokenization;
pub mod value;

pub const REVISION: &str = "1";
pub const RAW_VECTOR_CLIENT: &str = "raw-vector-storage/1";

pub fn valid_label(value: &str) -> bool {
    static LABEL: OnceLock<Option<Regex>> = OnceLock::new();
    let re = LABEL.get_or_init(|| Regex::new(r"^[a-z][a-z0-9_-]{0,95}$").ok());
    re.as_ref().is_some_and(|r| r.is_match(value))
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Usage {
    pub input_tokens: Option<i64>,
    pub output_tokens: Option<i64>,
    pub total_tokens: Option<i64>,
    pub cached_input_tokens: Option<i64>,
    pub cache_write_input_tokens: Option<i64>,
    pub reasoning_tokens: Option<i64>,
    pub media_units: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Text {
    pub pointer: String,
    pub value: String,
}

#[derive(Debug, Error)]
pub enum OperationError {
    #[error(transparent)]
    Incompatibility(#[from] Incompatibility),
    #[error(transparent)]
    Oif(#[from] OifError),
    #[error("{0}")]
    Registry(&'static str),
}

impl OperationError {
    pub fn incompatibility(&self) -> Option<&Incompatibility> {
        match self {
            Self::Incompatibility(inc) => Some(inc),
            _ => None,
        }
    }
}

pub type FieldValidator = Arc<dyn Fn(&Value) -> Result<(), OperationError> + Send + Sync>;

#[derive(Clone)]
pub struct Field {
    pub schema: Vec<u8>,
    pub validate: FieldValidator,
}

impl fmt::Debug for Field {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Field")
            .field("schema_len", &self.schema.len())
            .finish_non_exhaustive()
    }
}

impl Field {
    pub fn new<F>(schema: Vec<u8>, validate: F) -> Self
    where
        F: Fn(&Value) -> Result<(), OperationError> + Send + Sync + 'static,
    {
        Self {
            schema,
            validate: Arc::new(validate),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Address {
    pub family_path: String,
    pub relative_path: String,
}

impl Address {
    pub fn family(path: impl Into<String>) -> Self {
        Self {
            family_path: path.into(),
            relative_path: String::new(),
        }
    }

    pub fn relative(path: impl Into<String>) -> Self {
        Self {
            family_path: String::new(),
            relative_path: path.into(),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Default)]
pub enum Transport {
    #[default]
    Json,
    GetQuery,
    Poll202,
}

impl Transport {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Json => "json",
            Self::GetQuery => "get-query",
            Self::Poll202 => "poll-202",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum PollState {
    Pending,
    Succeeded,
    Failed,
}

impl PollState {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Pending => "pending",
            Self::Succeeded => "succeeded",
            Self::Failed => "failed",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct OperationWireRequest {
    pub query: BTreeMap<String, String>,
    pub body: Vec<u8>,
}

pub type QueryFn =
    Arc<dyn Fn(&Request) -> Result<BTreeMap<String, String>, OperationError> + Send + Sync>;
pub type WireFn =
    Arc<dyn Fn(&OperationView) -> Result<OperationWireRequest, OperationError> + Send + Sync>;
pub type PollFn = Arc<dyn Fn(&Document) -> Result<PollState, OperationError> + Send + Sync>;
pub type CancelPollFn = Arc<dyn Fn(&str) -> Option<(&'static str, String)> + Send + Sync>;

#[derive(Clone, Default)]
pub enum TransportShape {
    #[default]
    Json,
    GetQuery {
        query: QueryFn,
    },
    Poll202 {
        wire: WireFn,
        poll: PollFn,
        cancel_poll: Option<CancelPollFn>,
    },
}

impl fmt::Debug for TransportShape {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Json => f.write_str("TransportShape::Json"),
            Self::GetQuery { .. } => f.write_str("TransportShape::GetQuery"),
            Self::Poll202 { .. } => f.write_str("TransportShape::Poll202"),
        }
    }
}

impl TransportShape {
    pub const fn kind(&self) -> Transport {
        match self {
            Self::Json => Transport::Json,
            Self::GetQuery { .. } => Transport::GetQuery,
            Self::Poll202 { .. } => Transport::Poll202,
        }
    }
}

#[derive(Debug, Clone)]
pub enum OperationView {
    ModerationRequest(classification::ModerationRequest),
    ModerationResult(classification::ModerationResult),
    PredictRequest(classification::PredictRequest),
    PredictResult(classification::PredictResult),
    ScoringRequest(classification::ScoringRequest),
    ScoringResult(classification::ScoringResult),
    DecisionRequest(decision::DecisionRequest),
    DecisionResult(decision::DecisionResult),
    EmbeddingRequest(embeddings::EmbeddingRequest),
    EmbeddingResult(embeddings::EmbeddingResult),
    OcrRequest(ocr::OcrRequest),
    OcrResult(ocr::OcrResult),
    RerankRequest(rerank::RerankRequest),
    RerankResult(rerank::RerankResult),
    SearchRequest(search::SearchRequest),
    SearchResult(search::SearchResult),
    TokenCountRequest(tokenization::CountRequest),
    TokenCountResult(tokenization::CountResult),
    TokenizeRequest(tokenization::TokenizeRequest),
    TokenizeResult(tokenization::TokenizeResult),
}

impl OperationView {
    pub fn schema(&self) -> Identity {
        let id = match self {
            Self::ModerationRequest(_) | Self::ModerationResult(_) => "moderation",
            Self::PredictRequest(_) | Self::PredictResult(_) => "classification",
            Self::ScoringRequest(_) | Self::ScoringResult(_) => "scoring",
            Self::DecisionRequest(_) | Self::DecisionResult(_) => "decision",
            Self::EmbeddingRequest(_) | Self::EmbeddingResult(_) => "embeddings",
            Self::OcrRequest(_) | Self::OcrResult(_) => "ocr",
            Self::RerankRequest(_) | Self::RerankResult(_) => "rerank",
            Self::SearchRequest(_) | Self::SearchResult(_) => "search",
            Self::TokenCountRequest(_)
            | Self::TokenCountResult(_)
            | Self::TokenizeRequest(_)
            | Self::TokenizeResult(_) => "token_count",
        };
        Identity::new(id, REVISION)
    }
}

pub type RequestFn = Arc<dyn Fn(&Request) -> Result<OperationView, OperationError> + Send + Sync>;
pub type ResultFn =
    Arc<dyn Fn(&Request, &OifResult) -> Result<OperationView, OperationError> + Send + Sync>;
pub type ValidateRouteFn = Arc<dyn Fn(&Request, &str) -> Result<(), OperationError> + Send + Sync>;
pub type BindModelFn =
    Arc<dyn Fn(&Document, &str) -> Result<Vec<Change>, OperationError> + Send + Sync>;
pub type EstimateFn = Arc<dyn Fn(&OperationView) -> i64 + Send + Sync>;
pub type UsageFn = Arc<dyn Fn(&OperationView) -> Option<Usage> + Send + Sync>;
pub type RequiredClientFn = Arc<dyn Fn(&OperationView) -> String + Send + Sync>;
pub type InputTextFn = Arc<dyn Fn(&Request) -> Result<Vec<Text>, OperationError> + Send + Sync>;
pub type OutputTextFn = Arc<dyn Fn(&OifResult) -> Result<Vec<Text>, OperationError> + Send + Sync>;
pub type DocumentLocationFn = Arc<dyn Fn(&Request) -> Option<String> + Send + Sync>;
pub type FetchedDocumentFn = Arc<dyn Fn(&Request) -> bool + Send + Sync>;
pub type ProbeFn = Arc<dyn Fn(&str) -> Vec<u8> + Send + Sync>;

#[derive(Clone)]
pub struct Dialect {
    pub identity: Identity,
    pub operation: Identity,
    pub surface: String,
    pub label: String,
    pub documentation: String,
    pub address: Address,
    pub transport: TransportShape,
    pub request_schema: Vec<u8>,
    pub result_schema: Vec<u8>,
    pub defaults: BTreeMap<String, Field>,
    pub request: RequestFn,
    pub result: ResultFn,
    pub validate_route: Option<ValidateRouteFn>,
    pub bind_model: Option<BindModelFn>,
    pub bind_result_model: Option<BindModelFn>,
    pub estimate: Option<EstimateFn>,
    pub usage: Option<UsageFn>,
    pub required_client: Option<RequiredClientFn>,
    pub input_text: Option<InputTextFn>,
    pub output_text: Option<OutputTextFn>,
    pub document_location: Option<DocumentLocationFn>,
    pub fetched_document: Option<FetchedDocumentFn>,
    pub probe: ProbeFn,
    pub evidence: String,
}

impl fmt::Debug for Dialect {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Dialect")
            .field("identity", &self.identity)
            .field("operation", &self.operation)
            .field("surface", &self.surface)
            .field("label", &self.label)
            .field("address", &self.address)
            .field("transport", &self.transport)
            .field("evidence", &self.evidence)
            .finish_non_exhaustive()
    }
}

impl Dialect {
    pub const fn transport_kind(&self) -> Transport {
        self.transport.kind()
    }
}

pub type LowerFn = Arc<
    dyn Fn(&Request, &OperationView) -> Result<(Document, Vec<Provenance>), OperationError>
        + Send
        + Sync,
>;
pub type ValidateEffectiveFn =
    Arc<dyn Fn(&Request, &Request) -> Result<(), OperationError> + Send + Sync>;
pub type ProjectFn = Arc<
    dyn Fn(&Request, &OifResult, &OperationView, &str) -> Result<Document, OperationError>
        + Send
        + Sync,
>;

#[derive(Clone)]
pub struct Mapping {
    pub source: Identity,
    pub target: Identity,
    pub lower: LowerFn,
    pub validate_effective: Option<ValidateEffectiveFn>,
    pub project: ProjectFn,
    pub evidence: String,
}

impl fmt::Debug for Mapping {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Mapping")
            .field("source", &self.source)
            .field("target", &self.target)
            .field("evidence", &self.evidence)
            .finish_non_exhaustive()
    }
}

#[derive(Debug, Clone, Default)]
pub struct Registry {
    dialects: BTreeMap<(String, String), Dialect>,
    mappings: HashMap<(Identity, Identity), Mapping>,
}

impl Registry {
    pub fn new(dialects: Vec<Dialect>, mappings: Vec<Mapping>) -> Result<Self, OperationError> {
        if dialects.len() > 256 {
            return Err(OperationError::Registry(
                "duplicate or excessive dialect registration",
            ));
        }
        let mut registered = BTreeMap::new();
        for d in dialects {
            validate_dialect(&d)?;
            let key = (d.identity.id.clone(), d.identity.revision.clone());
            if registered.insert(key, d).is_some() {
                return Err(OperationError::Registry(
                    "duplicate or excessive dialect registration",
                ));
            }
        }
        if mappings.len() > 1024 {
            return Err(OperationError::Registry(
                "mapping requires registered matching operations and complete directions",
            ));
        }
        let mut registered_mappings = HashMap::new();
        for m in mappings {
            let src = registered.get(&(m.source.id.clone(), m.source.revision.clone()));
            let dst = registered.get(&(m.target.id.clone(), m.target.revision.clone()));
            match (src, dst) {
                (Some(a), Some(b)) if a.operation == b.operation && !m.evidence.is_empty() => {}
                _ => {
                    return Err(OperationError::Registry(
                        "mapping requires registered matching operations and complete directions",
                    ));
                }
            }
            let key = (m.source.clone(), m.target.clone());
            if registered_mappings.insert(key, m).is_some() {
                return Err(OperationError::Registry("duplicate mapping registration"));
            }
        }
        Ok(Self {
            dialects: registered,
            mappings: registered_mappings,
        })
    }

    pub fn lookup(&self, id: &str, revision: &str) -> Option<Dialect> {
        self.dialects
            .get(&(id.to_owned(), revision.to_owned()))
            .cloned()
    }

    pub fn mapping(&self, source: &Identity, target: &Identity) -> Option<Mapping> {
        self.mappings
            .get(&(source.clone(), target.clone()))
            .cloned()
    }

    pub fn dialects(&self) -> Vec<Dialect> {
        let mut out: Vec<Dialect> = self.dialects.values().cloned().collect();
        out.sort_by(|a, b| a.identity.id.cmp(&b.identity.id));
        out
    }

    pub fn supports(&self, operation: &str, surface: &str, mode: &str) -> bool {
        if mode != "unary" {
            return false;
        }
        self.dialects
            .values()
            .any(|d| d.operation.id == operation && (surface == d.surface || surface == "native"))
    }

    pub fn has_operation(&self, id: &str) -> bool {
        self.dialects.values().any(|d| d.operation.id == id)
    }

    pub fn supports_target(&self, target: &Identity, surface: &str, mode: &str) -> bool {
        if mode != "unary" {
            return false;
        }
        let Some(d) = self
            .dialects
            .get(&(target.id.clone(), target.revision.clone()))
        else {
            return false;
        };
        if surface == "native" || d.surface == surface {
            return true;
        }
        self.mappings.keys().any(|(src, dst)| {
            dst == target
                && self
                    .dialects
                    .get(&(src.id.clone(), src.revision.clone()))
                    .is_some_and(|sd| sd.surface == surface)
        })
    }
}

fn validate_dialect(d: &Dialect) -> Result<(), OperationError> {
    if !valid_label(&d.identity.id)
        || d.identity.revision.is_empty()
        || !valid_label(&d.operation.id)
        || d.operation.revision.is_empty()
        || d.evidence.is_empty()
        || d.label.is_empty()
    {
        return Err(OperationError::Registry(
            "unary dialect requires bounded identities, codecs, probe and evidence",
        ));
    }
    let has_family = !d.address.family_path.is_empty();
    let has_relative = !d.address.relative_path.is_empty();
    if has_family == has_relative {
        return Err(OperationError::Registry(
            "unary dialect requires one addressing contract",
        ));
    }
    Ok(())
}
