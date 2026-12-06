use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct OpenAiScope {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub project_ids: Vec<String>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AnthropicScope {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub workspace_ids: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AwsScope {
    pub payer_account_id: String,
    pub bucket: String,
    pub report_prefix: String,
    pub region: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub linked_account_ids: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AzureScope {
    pub billing_scope: String,
    pub export_name: String,
    pub storage_account: String,
    pub container: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub prefix: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub subscription_ids: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct GoogleScope {
    pub billing_account_id: String,
    pub bigquery_project_id: String,
    pub dataset_id: String,
    pub table_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub project_ids: Vec<String>,
}

pub fn validate_api_key(key: &str) -> Result<(), Problem> {
    if !(20..=512).contains(&key.len()) {
        return Err(Problem::invalid(
            "credential",
            "credential must be 20 to 512 bytes",
        ));
    }
    if key.bytes().any(|b| !(0x21..=0x7e).contains(&b)) {
        return Err(Problem::invalid(
            "credential",
            "credential must be printable ASCII without whitespace",
        ));
    }
    Ok(())
}

pub fn parse_openai_scope(raw: &[u8]) -> Result<OpenAiScope, Problem> {
    let scope: OpenAiScope = parse_optional_scope(raw)?;
    if scope.project_ids.len() > 100 {
        return Err(Problem::invalid(
            "scope.project_ids",
            "at most 100 project_ids",
        ));
    }
    if scope
        .project_ids
        .iter()
        .any(|id| !valid_prefixed_id(id, "proj_"))
    {
        return Err(Problem::invalid(
            "scope.project_ids",
            "project_ids must look like proj_ followed by 1 to 64 letters or digits",
        ));
    }
    Ok(scope)
}

pub fn parse_anthropic_scope(raw: &[u8]) -> Result<AnthropicScope, Problem> {
    let scope: AnthropicScope = parse_optional_scope(raw)?;
    if scope.workspace_ids.len() > 100 {
        return Err(Problem::invalid(
            "scope.workspace_ids",
            "at most 100 workspace_ids",
        ));
    }
    if scope
        .workspace_ids
        .iter()
        .any(|id| id != "default" && !valid_prefixed_id(id, "wrkspc_"))
    {
        return Err(Problem::invalid(
            "scope.workspace_ids",
            "workspace_ids must look like wrkspc_ followed by 1 to 64 letters or digits, or be default",
        ));
    }
    Ok(scope)
}

pub fn parse_aws_scope(raw: &[u8]) -> Result<AwsScope, Problem> {
    let mut scope: AwsScope = serde_json::from_slice(raw).map_err(|_| {
        Problem::invalid(
            "scope",
            "AWS scope must be a JSON object with only AWS keys",
        )
    })?;
    if !is_aws_account(&scope.payer_account_id) {
        return Err(Problem::invalid(
            "scope.payer_account_id",
            "payer account ID must contain 12 digits",
        ));
    }
    if !valid_s3_bucket(&scope.bucket) {
        return Err(Problem::invalid(
            "scope.bucket",
            "bucket must be a valid S3 bucket name",
        ));
    }
    if scope.report_prefix.is_empty()
        || scope.report_prefix.len() > 1024
        || scope.report_prefix.starts_with('/')
        || scope.report_prefix.ends_with('/')
        || scope.report_prefix.contains("..")
        || scope.report_prefix.contains(['\r', '\n', '\0'])
    {
        return Err(Problem::invalid(
            "scope.report_prefix",
            "report prefix must name the CUR report",
        ));
    }
    if !valid_aws_region(&scope.region) {
        return Err(Problem::invalid(
            "scope.region",
            "region must be an AWS region",
        ));
    }
    if scope.linked_account_ids.len() > 100 {
        return Err(Problem::invalid(
            "scope.linked_account_ids",
            "at most 100 linked accounts",
        ));
    }
    if scope
        .linked_account_ids
        .iter()
        .any(|id| !is_aws_account(id))
    {
        return Err(Problem::invalid(
            "scope.linked_account_ids",
            "linked account IDs must contain 12 digits",
        ));
    }
    scope.linked_account_ids.sort();
    Ok(scope)
}

pub fn parse_azure_scope(raw: &[u8]) -> Result<AzureScope, Problem> {
    if raw.len() > 16_384 {
        return Err(Problem::invalid(
            "scope",
            "Azure scope document is too large",
        ));
    }
    let mut scope: AzureScope = serde_json::from_slice(raw).map_err(|_| {
        Problem::invalid(
            "scope",
            "Provide a billing scope, export name, storage account, container, and optional prefix and subscription IDs.",
        )
    })?;
    let valid_storage = (3..=24).contains(&scope.storage_account.len())
        && scope
            .storage_account
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit());
    let valid_container = (3..=63).contains(&scope.container.len())
        && !scope.container.contains("--")
        && scope.container.as_bytes()[0].is_ascii_alphanumeric()
        && scope.container.as_bytes()[scope.container.len() - 1].is_ascii_alphanumeric()
        && scope
            .container
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-');
    if !scope.billing_scope.starts_with('/')
        || !valid_azure_path(&scope.billing_scope, true)
        || scope.export_name.is_empty()
        || !valid_azure_path(&scope.export_name, false)
        || !valid_storage
        || !valid_container
        || !valid_azure_path(&scope.prefix, true)
        || scope.subscription_ids.len() > 100
    {
        return Err(Problem::invalid(
            "scope",
            "Provide a billing scope, export name, storage account, container, and optional prefix and subscription IDs.",
        ));
    }
    for id in &mut scope.subscription_ids {
        let lower = id.to_ascii_lowercase();
        if uuid::Uuid::parse_str(&lower).is_err() {
            return Err(Problem::invalid(
                "scope.subscription_ids",
                "Subscription IDs must be UUIDs.",
            ));
        }
        *id = lower;
    }
    scope.prefix = scope.prefix.trim_matches('/').to_owned();
    scope.subscription_ids.sort();
    scope.subscription_ids.dedup();
    Ok(scope)
}

pub fn parse_google_scope(raw: &[u8]) -> Result<GoogleScope, Problem> {
    let mut scope: GoogleScope = serde_json::from_slice(raw).map_err(|_| {
        Problem::invalid(
            "scope",
            "Google scope must be an object containing only supported fields",
        )
    })?;
    if !valid_google_billing_account(&scope.billing_account_id)
        || !valid_google_project_id(&scope.bigquery_project_id)
        || scope.dataset_id.is_empty()
        || scope.dataset_id.len() > 1024
        || !scope
            .dataset_id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'_')
        || scope.table_id.is_empty()
        || scope.table_id.len() > 1024
    {
        return Err(Problem::invalid(
            "scope",
            "Google billing account, BigQuery project, dataset and table must be valid identifiers",
        ));
    }
    if scope.project_ids.len() > 100 {
        return Err(Problem::invalid(
            "scope.project_ids",
            "at most 100 project IDs",
        ));
    }
    if scope
        .project_ids
        .iter()
        .any(|id| !valid_google_project_id(id))
    {
        return Err(Problem::invalid(
            "scope.project_ids",
            "project IDs must be valid Google project identifiers",
        ));
    }
    scope.project_ids.sort();
    Ok(scope)
}

fn parse_optional_scope<T: Default + for<'de> Deserialize<'de>>(raw: &[u8]) -> Result<T, Problem> {
    let trimmed = std::str::from_utf8(raw).unwrap_or("").trim();
    if trimmed.is_empty() || trimmed == "null" {
        return Ok(T::default());
    }
    serde_json::from_str(trimmed).map_err(|_| {
        Problem::invalid(
            "scope",
            "scope must be a JSON object with only the source's keys",
        )
    })
}

fn valid_prefixed_id(value: &str, prefix: &str) -> bool {
    let Some(rest) = value.strip_prefix(prefix) else {
        return false;
    };
    (1..=64).contains(&rest.len()) && rest.bytes().all(|b| b.is_ascii_alphanumeric())
}

fn is_aws_account(value: &str) -> bool {
    value.len() == 12 && value.bytes().all(|b| b.is_ascii_digit())
}

fn valid_s3_bucket(value: &str) -> bool {
    let bytes = value.as_bytes();
    (3..=63).contains(&bytes.len())
        && (bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit())
        && (bytes[bytes.len() - 1].is_ascii_lowercase() || bytes[bytes.len() - 1].is_ascii_digit())
        && !value.contains("..")
        && bytes
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'-' | b'.'))
}

fn valid_aws_region(value: &str) -> bool {
    if value.len() > 64 {
        return false;
    }
    let parts: Vec<&str> = value.split('-').collect();
    parts.len() >= 3
        && parts[0].len() == 2
        && parts[0].bytes().all(|b| b.is_ascii_lowercase())
        && parts[parts.len() - 1].bytes().all(|b| b.is_ascii_digit())
        && !parts[parts.len() - 1].is_empty()
        && parts[1..parts.len() - 1].iter().all(|p| {
            !p.is_empty()
                && p.bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
        })
}

fn valid_azure_path(value: &str, allow_slash: bool) -> bool {
    value.len() <= 1024
        && !value.contains(['\\', '?', '#', '\0', '\r', '\n'])
        && (allow_slash || !value.contains('/'))
        && !value.split('/').any(|part| matches!(part, "." | ".."))
}

fn valid_google_billing_account(value: &str) -> bool {
    let parts: Vec<&str> = value.split('-').collect();
    parts.len() == 3
        && parts.iter().all(|p| {
            p.len() == 6
                && p.bytes()
                    .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit())
        })
}

fn valid_google_project_id(value: &str) -> bool {
    let project = value.rsplit_once(':').map_or(value, |(_, p)| p);
    let bytes = project.as_bytes();
    (6..=30).contains(&bytes.len())
        && bytes[0].is_ascii_lowercase()
        && (bytes[bytes.len() - 1].is_ascii_lowercase() || bytes[bytes.len() - 1].is_ascii_digit())
        && bytes
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}
