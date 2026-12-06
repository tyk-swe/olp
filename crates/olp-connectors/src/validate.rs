use std::collections::HashSet;

use chrono::NaiveDate;
use olp_domain::vendors;
use olp_platform::egress::Policy;
use url::Url;

use crate::addressing::default_profile_endpoint;
use crate::config::{ConnectorConfig, generation_family};
use crate::hosting::{is_valid_vertex_destination, valid_cloud_identifier, vertex_resource};
use crate::kind::ConnectorKind;
use crate::profile::Profile;

impl ConnectorConfig {
    pub fn validate_profile(&self) -> Result<Profile, String> {
        if self.plugin.is_none() && !self.plugin_options.is_empty() {
            return Err("only plugin profiles declare options".to_owned());
        }
        if self.profile_id.is_empty() || self.profile_revision.is_empty() {
            return Err(
                "provider configuration requires profile_id and profile_revision".to_owned(),
            );
        }
        let profile = self.profile()?;
        if profile.kind != self.kind || !profile.authentication.contains(&self.auth_mode) {
            return Err(
                "profile, connector kind and authentication are not a supported composition"
                    .to_owned(),
            );
        }
        if let Some(required) = profile.reviewed_vendor()
            && self.vendor_id != required
        {
            return Err(format!(
                "{} profile requires its reviewed vendor",
                profile.vendor_family()
            ));
        }
        if generation_family(&profile.dialect).is_some()
            && let Some(contract) = vendors::lookup(&self.vendor_id)
            && !contract.dialects.is_empty()
            && !contract.speaks(&profile.dialect)
        {
            return Err(
                "the vendor's reviewed contract does not include the profile's dialect".to_owned(),
            );
        }
        self.validate_semantic_headers_and_query(&profile)?;
        Ok(profile)
    }

    fn validate_semantic_headers_and_query(&self, profile: &Profile) -> Result<(), String> {
        if self.semantic_headers.len() > 16 || self.query_settings.len() > 16 {
            return Err("use at most 16 semantic headers and query settings".to_owned());
        }
        let mut seen = HashSet::with_capacity(self.semantic_headers.len());
        for (name, value) in &self.semantic_headers {
            let lower = name.to_ascii_lowercase();
            let allowed = profile
                .semantic_headers
                .iter()
                .any(|h| h.eq_ignore_ascii_case(name));
            if !seen.insert(lower)
                || !allowed
                || value.len() > 2048
                || value.contains(['\r', '\n', '\0'])
            {
                return Err(
                    "semantic header is duplicated, malformed or outside the profile allowlist"
                        .to_owned(),
                );
            }
            if self
                .credential_headers
                .iter()
                .any(|h| h.eq_ignore_ascii_case(name))
            {
                return Err("semantic headers cannot also be credential headers".to_owned());
            }
            if name.eq_ignore_ascii_case("Anthropic-Version") && value != &profile.dialect_revision
            {
                return Err("Anthropic version must match the selected profile revision".to_owned());
            }
        }
        for (name, value) in &self.query_settings {
            if name == "$xgafv" && value != "1" && value != "2" {
                return Err("Google $xgafv query value must be 1 or 2".to_owned());
            }
            if name == "api-version" && value != &self.api_version {
                return Err("api-version query must match the configured API revision".to_owned());
            }
            if !profile.query_settings.contains(name)
                || value.len() > 2048
                || value.contains(['\r', '\n', '\0'])
            {
                return Err("query setting is outside the profile allowlist".to_owned());
            }
        }
        Ok(())
    }

    pub fn validate(&self, policy: &Policy) -> Result<(), String> {
        policy
            .validate_connection(self.network.as_ref())
            .map_err(|err| err.to_string())?;
        let _profile = self.validate_profile()?;
        let parsed = policy
            .validate_endpoint(&self.endpoint)
            .map_err(|err| err.to_string())?;
        if self.kind == ConnectorKind::VertexAi {
            let expected = default_profile_endpoint(
                self.kind,
                &self.profile_id,
                &self.cloud_region,
                &self.cloud_project,
            );
            let custom_roots = self
                .network
                .as_ref()
                .is_some_and(|n| !n.trust_roots_pem.is_empty());
            if !is_valid_vertex_destination(&parsed, &expected, &self.cloud_region, custom_roots) {
                return Err(
                    "Vertex credentials require the Google endpoint for the configured location and system trust roots"
                        .to_owned(),
                );
            }
        }
        self.validate_hosting_endpoint(&parsed)?;
        self.validate_kind_context(&parsed)
    }

    fn validate_hosting_endpoint(&self, url: &Url) -> Result<(), String> {
        let traits = self.traits();
        if !traits.google_service.is_empty() {
            let expected_path = format!(
                "/v1/{}{}",
                vertex_resource(&self.cloud_project, &self.cloud_region),
                traits.vertex_path
            );
            if url.path() != expected_path {
                return Err(traits.misplaced_error.to_owned());
            }
        }
        match self.hosting().as_str() {
            "azure-v1" => {
                if !matches!(url.path(), "" | "/openai/v1") {
                    return Err(
                        "Azure v1 endpoint must be the resource origin or /openai/v1".to_owned(),
                    );
                }
                if !self.api_version.is_empty()
                    || !self.cloud_project.is_empty()
                    || !self.cloud_region.is_empty()
                {
                    return Err(
                        "Azure v1 does not use a dated api_version, project or region field"
                            .to_owned(),
                    );
                }
            }
            "azure-responses-legacy"
                if !url.path().is_empty()
                    || !self.cloud_project.is_empty()
                    || !self.cloud_region.is_empty()
                    || !valid_dated_version(&self.api_version, 2020) =>
            {
                return Err(
                    "legacy Azure Responses requires a resource origin and dated API version"
                        .to_owned(),
                );
            }
            _ => {}
        }
        Ok(())
    }

    fn validate_kind_context(&self, url: &Url) -> Result<(), String> {
        if matches!(
            self.hosting().as_str(),
            "azure-v1" | "azure-responses-legacy"
        ) {
            return Ok(());
        }
        match self.kind {
            ConnectorKind::AzureAiSearch => {
                if self.profile_id != "azure-ai-search"
                    || !url.path().is_empty()
                    || self.api_version != "2025-09-01"
                {
                    return Err(
                        "Azure AI Search requires its dedicated profile, a service origin and api_version 2025-09-01"
                            .to_owned(),
                    );
                }
            }
            ConnectorKind::AzureOpenAi => {
                if !url.path().is_empty()
                    || !model_valid(self.kind, &self.deployment)
                    || !valid_dated_version(&self.api_version, 2020)
                {
                    return Err(
                        "Azure OpenAI requires a resource origin, valid deployment, and dated api_version"
                            .to_owned(),
                    );
                }
            }
            ConnectorKind::VertexAi => {
                if !valid_cloud_identifier(&self.cloud_region)
                    || !valid_cloud_identifier(&self.cloud_project)
                {
                    return Err("Vertex requires a project and location".to_owned());
                }
            }
            ConnectorKind::Bedrock => {
                if !valid_cloud_identifier(&self.cloud_region) {
                    return Err("Bedrock requires an AWS region".to_owned());
                }
            }
            ConnectorKind::SageMaker => {
                if !valid_cloud_identifier(&self.cloud_region) || !url.path().is_empty() {
                    return Err(
                        "SageMaker uses a runtime endpoint origin and AWS region".to_owned()
                    );
                }
            }
            ConnectorKind::Watsonx => {
                if !valid_cloud_identifier(&self.cloud_region)
                    || !valid_cloud_identifier(&self.cloud_project)
                    || !url.path().is_empty()
                {
                    return Err(
                        "watsonx uses a regional endpoint origin, region and project".to_owned(),
                    );
                }
                if !self.api_version.is_empty() && !valid_dated_version(&self.api_version, 2024) {
                    return Err("watsonx api_version must be a YYYY-MM-DD date".to_owned());
                }
            }
            _ => {
                if !self.cloud_region.is_empty()
                    || !self.cloud_project.is_empty()
                    || !self.deployment.is_empty()
                    || !self.api_version.is_empty()
                {
                    return Err("Cloud context applies only to cloud connectors".to_owned());
                }
            }
        }
        Ok(())
    }
}

pub fn model_valid(kind: ConnectorKind, model: &str) -> bool {
    if model.is_empty() {
        return false;
    }
    match kind {
        ConnectorKind::SageMaker => valid_sagemaker_model(model),
        ConnectorKind::Watsonx => valid_watsonx_model(model),
        ConnectorKind::Bedrock => {
            model.len() <= 2048
                && !model.contains("..")
                && model.as_bytes()[0].is_ascii_alphanumeric()
                && model.bytes().all(|b| {
                    b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'/' | b'-')
                })
        }
        ConnectorKind::AzureOpenAi | ConnectorKind::Gemini | ConnectorKind::VertexAi => {
            let trimmed = model.strip_prefix("models/").unwrap_or(model);
            valid_identifier_128(trimmed) && !model.ends_with('.')
        }
        _ => !model.contains(['\0', '\r', '\n']),
    }
}

pub(crate) fn valid_vertex_openai_model(model: &str) -> bool {
    let Some((publisher, name)) = model.split_once('/') else {
        return false;
    };
    !model.contains("..")
        && valid_cloud_identifier(publisher)
        && publisher.len() <= 63
        && !name.is_empty()
        && name.len() <= 128
        && name.as_bytes()[0].is_ascii_alphanumeric()
        && name
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'@' | b':' | b'-'))
}

fn valid_identifier_128(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=128).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
}

fn valid_sagemaker_model(model: &str) -> bool {
    let parts: Vec<&str> = model.split('/').collect();
    if parts.is_empty() || parts.len() > 2 {
        return false;
    }
    parts.iter().all(|part| {
        let bytes = part.as_bytes();
        !bytes.is_empty()
            && bytes.len() <= 63
            && bytes[0].is_ascii_alphanumeric()
            && bytes[bytes.len() - 1].is_ascii_alphanumeric()
            && bytes
                .iter()
                .all(|&b| b.is_ascii_alphanumeric() || b == b'-')
    })
}

fn valid_watsonx_model(model: &str) -> bool {
    model.len() <= 256
        && !model.contains("..")
        && model.split('/').all(|seg| {
            let bytes = seg.as_bytes();
            !bytes.is_empty()
                && bytes[0].is_ascii_alphanumeric()
                && bytes
                    .iter()
                    .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'-'))
        })
}

fn valid_dated_version(version: &str, min_year: i32) -> bool {
    let trimmed = version.strip_suffix("-preview").unwrap_or(version);
    NaiveDate::parse_from_str(trimmed, "%Y-%m-%d")
        .is_ok_and(|d| d >= NaiveDate::from_ymd_opt(min_year, 1, 1).unwrap_or(d))
}
