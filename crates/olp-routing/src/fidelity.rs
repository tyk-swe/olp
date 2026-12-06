use olp_domain::oif;
use serde::{Deserialize, Serialize};

use crate::error::RoutingError;

pub const FIDELITY_STRICT: &str = "strict";
pub const FIDELITY_TRANSFORMED: &str = "transformed";

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct RouteFidelity {
    #[serde(default)]
    pub mode: String,
}

impl RouteFidelity {
    pub fn strict() -> Self {
        Self {
            mode: FIDELITY_STRICT.to_owned(),
        }
    }

    pub fn transformed() -> Self {
        Self {
            mode: FIDELITY_TRANSFORMED.to_owned(),
        }
    }

    pub fn is_strict(&self) -> bool {
        self.mode != FIDELITY_TRANSFORMED
    }

    pub fn validate(&self) -> Result<(), RoutingError> {
        match self.mode.as_str() {
            FIDELITY_STRICT | FIDELITY_TRANSFORMED => Ok(()),
            _ => Err(RoutingError::invalid(
                "fidelity.mode must be strict or transformed",
            )),
        }
    }
}

pub fn decode_fidelity(raw: &[u8]) -> Result<RouteFidelity, RoutingError> {
    let trimmed = raw.trim_ascii();
    if trimmed.is_empty() || trimmed == b"null" {
        return Ok(RouteFidelity::strict());
    }
    let doc = oif::parse_json(
        trimmed,
        oif::Limits {
            max_bytes: 256,
            max_depth: 2,
            max_nodes: 4,
        },
    )
    .map_err(|_| {
        RoutingError::invalid("fidelity must be an object with a strict or transformed mode")
    })?;
    let root = doc.root();
    if root.kind() != oif::Kind::Object {
        return Err(RoutingError::invalid(
            "fidelity must be an object with a strict or transformed mode",
        ));
    }
    for member in root.members() {
        if member.name != "mode" {
            return Err(RoutingError::invalid("fidelity only accepts mode"));
        }
    }
    let Some(value) = root.lookup("mode") else {
        return Ok(RouteFidelity::strict());
    };
    let Some(mode) = value.text() else {
        return Err(RoutingError::invalid(
            "fidelity.mode must be strict or transformed",
        ));
    };
    let fidelity = RouteFidelity { mode };
    fidelity.validate()?;
    Ok(fidelity)
}
