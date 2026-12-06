use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

pub const MAX_BODY_BYTES: i64 = 1 << 30;

pub const fn valid_body_limit(value: Option<i64>) -> bool {
    match value {
        None => true,
        Some(limit) => limit > 0 && limit <= MAX_BODY_BYTES,
    }
}

pub const fn lower_body_limit(installation: i64, route: Option<i64>) -> i64 {
    match route {
        Some(limit) if limit > 0 && limit < installation => limit,
        _ => installation,
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SurfaceName {
    OpenAi,
    Anthropic,
    Gemini,
    Bedrock,
    Management,
}

impl SurfaceName {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::OpenAi => "openai",
            Self::Anthropic => "anthropic",
            Self::Gemini => "gemini",
            Self::Bedrock => "bedrock",
            Self::Management => "management",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct Surface {
    pub name: SurfaceName,
    pub inference: bool,
}

impl Surface {
    pub const fn management() -> Self {
        Self {
            name: SurfaceName::Management,
            inference: false,
        }
    }

    pub const fn inference(name: SurfaceName) -> Self {
        Self {
            name,
            inference: true,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Prefix {
    pub path: &'static str,
    pub surface: Surface,
    pub gateway_catch_all: bool,
    pub management_catch_all: bool,
}

pub const RESERVED: &[Prefix] = &[
    Prefix {
        path: "/mcp",
        surface: Surface::inference(SurfaceName::OpenAi),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/mcp/",
        surface: Surface::inference(SurfaceName::OpenAi),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/a2a/",
        surface: Surface::inference(SurfaceName::Management),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/code/",
        surface: Surface::inference(SurfaceName::OpenAi),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/v1/",
        surface: Surface::inference(SurfaceName::OpenAi),
        gateway_catch_all: true,
        management_catch_all: false,
    },
    Prefix {
        path: "/native/",
        surface: Surface::inference(SurfaceName::OpenAi),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/anthropic/",
        surface: Surface::inference(SurfaceName::Anthropic),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/gemini/",
        surface: Surface::inference(SurfaceName::Gemini),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/ws/",
        surface: Surface::inference(SurfaceName::Gemini),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/bedrock/",
        surface: Surface::inference(SurfaceName::Bedrock),
        gateway_catch_all: true,
        management_catch_all: false,
    },
    Prefix {
        path: "/api/",
        surface: Surface::management(),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/scim/",
        surface: Surface::management(),
        gateway_catch_all: false,
        management_catch_all: true,
    },
    Prefix {
        path: "/v1beta/",
        surface: Surface::management(),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/openai/",
        surface: Surface::management(),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/health/",
        surface: Surface::management(),
        gateway_catch_all: false,
        management_catch_all: false,
    },
    Prefix {
        path: "/metrics",
        surface: Surface::management(),
        gateway_catch_all: false,
        management_catch_all: false,
    },
];

pub fn of(path: &str) -> Surface {
    if let Some(rest) = path.strip_prefix("/code/")
        && let Some((_slug, operation)) = rest.split_once('/')
        && (operation == "v1/messages" || operation.starts_with("v1/messages/"))
    {
        return Surface::inference(SurfaceName::Anthropic);
    }
    for prefix in RESERVED {
        if path == prefix.path || (prefix.path.ends_with('/') && path.starts_with(prefix.path)) {
            return prefix.surface;
        }
    }
    Surface::management()
}

pub const fn reserved() -> &'static [Prefix] {
    RESERVED
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct QueryError {
    pub param: &'static str,
    pub message: &'static str,
}

pub fn strip_non_semantic_query(
    surface_name: SurfaceName,
    query: &mut BTreeMap<String, Vec<String>>,
) -> Result<(), QueryError> {
    match surface_name {
        SurfaceName::Gemini => {
            if let Some(keys) = query.get("key") {
                if keys.len() != 1 || keys[0].is_empty() {
                    return Err(QueryError {
                        param: "key",
                        message: "Provide one non-empty API key query parameter.",
                    });
                }
                query.remove("key");
            }
        }
        SurfaceName::Anthropic => {
            if let Some(values) = query.get("beta")
                && values.len() == 1
                && values[0] == "true"
            {
                query.remove("beta");
            }
        }
        SurfaceName::OpenAi | SurfaceName::Bedrock | SurfaceName::Management => {}
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn classifies_inference_code_and_management_paths() {
        assert_eq!(
            of("/v1/chat/completions"),
            Surface::inference(SurfaceName::OpenAi)
        );
        assert_eq!(
            of("/code/my-route/v1/messages"),
            Surface::inference(SurfaceName::Anthropic)
        );
        assert_eq!(
            of("/code/my-route/v1/messages/count_tokens"),
            Surface::inference(SurfaceName::Anthropic)
        );
        assert_eq!(
            of("/code/my-route/v1/responses"),
            Surface::inference(SurfaceName::OpenAi)
        );
        assert_eq!(
            of("/ws/google.ai.generativelanguage"),
            Surface::inference(SurfaceName::Gemini)
        );
        assert_eq!(of("/api/v1/routes"), Surface::management());
        assert_eq!(of("/login"), Surface::management());
    }

    #[test]
    fn strips_surface_query_parameters_and_rejects_malformed_gemini_key() {
        let mut q = BTreeMap::from([("key".to_owned(), vec!["secret".to_owned()])]);
        strip_non_semantic_query(SurfaceName::Gemini, &mut q).expect("strip key");
        assert!(!q.contains_key("key"));

        let mut bad = BTreeMap::from([("key".to_owned(), vec![String::new()])]);
        let err = strip_non_semantic_query(SurfaceName::Gemini, &mut bad).expect_err("empty key");
        assert_eq!(err.param, "key");

        let mut anth = BTreeMap::from([("beta".to_owned(), vec!["true".to_owned()])]);
        strip_non_semantic_query(SurfaceName::Anthropic, &mut anth).expect("strip beta");
        assert!(!anth.contains_key("beta"));
    }

    #[test]
    fn body_limit_helpers() {
        assert!(valid_body_limit(None));
        assert!(valid_body_limit(Some(MAX_BODY_BYTES)));
        assert!(!valid_body_limit(Some(0)));
        assert!(!valid_body_limit(Some(MAX_BODY_BYTES + 1)));
        assert_eq!(lower_body_limit(1000, Some(500)), 500);
        assert_eq!(lower_body_limit(1000, Some(2000)), 1000);
        assert_eq!(lower_body_limit(1000, None), 1000);
    }
}
