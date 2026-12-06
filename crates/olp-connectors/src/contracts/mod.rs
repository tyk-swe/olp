pub mod duplex;
pub mod interaction;
pub mod media;
mod media_bind;
pub mod unary;
mod unary_plan;

use std::collections::BTreeMap;

use http::HeaderMap;
use olp_domain::oif::{Disposition, Incompatibility};

use crate::config::ConnectorConfig;
use crate::profile::Profile;

#[derive(Debug, Clone)]
pub struct SemanticBinding<'a> {
    pub provider: &'a ConnectorConfig,
    pub profile: &'a Profile,
    pub headers: &'a HeaderMap,
    pub query: &'a BTreeMap<String, String>,
    pub native: bool,
    pub evidence: &'a str,
}

pub fn bind_semantic(
    binding: &SemanticBinding<'_>,
) -> Result<(ConnectorConfig, Vec<Disposition>), Incompatibility> {
    let mut config = binding.provider.clone();
    let mut dispositions = Vec::new();

    for allowed in &binding.profile.semantic_headers {
        let Some(raw) = binding.headers.get(allowed.as_str()) else {
            continue;
        };
        let Ok(value) = raw.to_str() else {
            return Err(Incompatibility::new(
                "invalid_request",
                format!("/headers/{allowed}"),
                "semantic_header",
                "Semantic header value must be valid UTF-8.",
            ));
        };
        if !binding.native {
            return Err(Incompatibility::new(
                "target_capability",
                format!("/headers/{allowed}"),
                "native_semantic_header",
                "Caller semantic headers require a native dialect route.",
            ));
        }
        if let Some(configured) = config.semantic_headers.get(allowed)
            && configured != value
        {
            return Err(Incompatibility::new(
                "policy_conflict",
                format!("/headers/{allowed}"),
                "semantic_header_conflict",
                "Caller semantic header conflicts with the provider configuration.",
            ));
        }
        config
            .semantic_headers
            .insert(allowed.clone(), value.to_owned());
        dispositions.push(Disposition {
            field: format!("/headers/{allowed}"),
            disposition: "preserved".to_owned(),
            rule: "caller_semantic_header".to_owned(),
            evidence: binding.evidence.to_owned(),
        });
    }

    for allowed in &binding.profile.query_settings {
        let Some(value) = binding.query.get(allowed) else {
            continue;
        };
        if !binding.native {
            return Err(Incompatibility::new(
                "target_capability",
                format!("/query/{allowed}"),
                "native_query_setting",
                "Caller query settings require a native dialect route.",
            ));
        }
        if let Some(configured) = config.query_settings.get(allowed)
            && configured != value
        {
            return Err(Incompatibility::new(
                "policy_conflict",
                format!("/query/{allowed}"),
                "query_setting_conflict",
                "Caller query setting conflicts with the provider configuration.",
            ));
        }
        config.query_settings.insert(allowed.clone(), value.clone());
        dispositions.push(Disposition {
            field: format!("/query/{allowed}"),
            disposition: "preserved".to_owned(),
            rule: "caller_query_setting".to_owned(),
            evidence: binding.evidence.to_owned(),
        });
    }

    Ok((config, dispositions))
}
