use olp_connectors::{ConnectorConfig, ConnectorKind};

use crate::error::RoutingError;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RealtimeTemplate {
    pub(crate) model: String,
    pub(crate) profile_id: String,
    pub(crate) profile_revision: String,
    pub(crate) webrtc: bool,
}

impl RealtimeTemplate {
    pub fn model(&self) -> &str {
        &self.model
    }

    pub const fn webrtc(&self) -> bool {
        self.webrtc
    }

    pub fn admit_handshake(
        &self,
        raw_query: &str,
        headers: &[(String, Vec<String>)],
        route: &str,
    ) -> Result<(), RoutingError> {
        if self.profile_id.is_empty() || self.profile_revision.is_empty() || self.model.is_empty() {
            return Err(RoutingError::Incompatibility(
                "The selected target has no compiled realtime contract.".to_owned(),
            ));
        }
        admit_realtime_query(raw_query, route)?;
        admit_realtime_headers(headers)
    }
}

fn admit_realtime_query(raw_query: &str, route: &str) -> Result<(), RoutingError> {
    let mut model_count = 0_usize;
    let mut attribution_count = 0_usize;
    for part in raw_query.split('&').filter(|s| !s.is_empty()) {
        let (name, value) = part.split_once('=').unwrap_or((part, ""));
        match name {
            "model" => {
                model_count += 1;
                if model_count > 1 || value != route {
                    return Err(RoutingError::Incompatibility(
                        "Realtime requires exactly one published route model.".to_owned(),
                    ));
                }
            }
            "attribution" => {
                attribution_count += 1;
                if attribution_count > 1 {
                    return Err(RoutingError::Incompatibility(
                        "Realtime accepts at most one attribution value.".to_owned(),
                    ));
                }
            }
            _ => {
                return Err(RoutingError::Incompatibility(
                    "This realtime query control has no qualified native binding.".to_owned(),
                ));
            }
        }
    }
    if model_count != 1 {
        return Err(RoutingError::Incompatibility(
            "Realtime requires exactly one published route model.".to_owned(),
        ));
    }
    Ok(())
}

fn admit_realtime_headers(headers: &[(String, Vec<String>)]) -> Result<(), RoutingError> {
    let mut auth_count = 0_usize;
    for (name, values) in headers {
        if values.len() != 1 {
            return Err(RoutingError::Incompatibility(
                "Realtime does not admit repeated handshake headers.".to_owned(),
            ));
        }
        let lower = name.to_ascii_lowercase();
        if lower == "authorization" {
            auth_count += 1;
        }
        if !matches!(
            lower.as_str(),
            "authorization"
                | "connection"
                | "upgrade"
                | "sec-websocket-key"
                | "sec-websocket-version"
                | "sec-websocket-extensions"
                | "origin"
                | "user-agent"
                | "accept-encoding"
                | "x-olp-attribution"
                | "x-olp-end-user"
                | "x-olp-provider-credential"
                | "x-olp-agent-identity"
                | "forwarded"
                | "x-forwarded-for"
                | "x-forwarded-host"
                | "x-forwarded-proto"
                | "via"
                | "traceparent"
                | "tracestate"
        ) {
            return Err(RoutingError::Incompatibility(
                "This realtime handshake header has no qualified native binding.".to_owned(),
            ));
        }
    }
    if auth_count != 1 {
        return Err(RoutingError::Incompatibility(
            "Strict realtime requires one Authorization header.".to_owned(),
        ));
    }
    Ok(())
}

pub(crate) fn compile_realtime_template(
    conn: &ConnectorConfig,
    model: &str,
    webrtc: bool,
) -> Result<RealtimeTemplate, RoutingError> {
    let profile = conn.validate_profile().map_err(|_| {
        RoutingError::Incompatibility(
            "Strict realtime requires a registered versioned provider profile.".to_owned(),
        )
    })?;
    let mode = if webrtc { "webrtc" } else { "realtime" };
    let hosted = if webrtc {
        profile.kind == ConnectorKind::OpenAi && profile.hosting == "direct-openai"
    } else {
        (profile.kind == ConnectorKind::OpenAi && profile.hosting == "direct-openai")
            || (profile.kind == ConnectorKind::AzureOpenAi && profile.hosting == "azure-v1")
    };
    if profile.operation_dialect("realtime") != "openai-realtime"
        || !profile.operations.iter().any(|op| op == "realtime")
        || !conn.supports("realtime", "openai", mode)
        || !hosted
    {
        return Err(RoutingError::Incompatibility(
            "This provider profile has no strict OpenAI Realtime WebSocket contract.".to_owned(),
        ));
    }
    if conn.realtime_url(model).is_err() {
        return Err(RoutingError::Incompatibility(
            "This target cannot address its native realtime model.".to_owned(),
        ));
    }
    if !conn.semantic_headers.is_empty() || !conn.query_settings.is_empty() {
        return Err(RoutingError::Incompatibility(
            "Strict realtime has no qualified provider handshake overrides or implicit defaults."
                .to_owned(),
        ));
    }
    if conn
        .operation_defaults
        .get("realtime")
        .is_some_and(|d| !d.values.is_empty() || !d.native_options.is_empty())
    {
        return Err(RoutingError::Incompatibility(
            "Realtime defaults cannot be applied to opaque duplex events.".to_owned(),
        ));
    }
    if conn
        .bindings
        .get(model)
        .and_then(|b| b.defaults.get("realtime"))
        .is_some_and(|d| !d.values.is_empty() || !d.native_options.is_empty())
    {
        return Err(RoutingError::Incompatibility(
            "Realtime model defaults cannot be applied to opaque duplex events.".to_owned(),
        ));
    }
    Ok(RealtimeTemplate {
        model: conn.model(model),
        profile_id: profile.id,
        profile_revision: profile.revision,
        webrtc,
    })
}
