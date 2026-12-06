use std::fmt;

use serde::{Deserialize, Serialize};

pub mod retry_after;

pub use retry_after::{parse_retry_after, retry_after};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum Class {
    #[serde(rename = "connect")]
    Connect,
    #[serde(rename = "timeout")]
    Timeout,
    #[serde(rename = "rate_limit")]
    RateLimit,
    #[serde(rename = "upstream_server")]
    ServerError,
    #[serde(rename = "upstream_client")]
    ClientError,
    #[serde(rename = "credential")]
    Credential,
    #[serde(rename = "protocol")]
    Protocol,
    #[serde(rename = "cancelled")]
    Cancelled,
    #[serde(rename = "context_window")]
    ContextWindow,
    #[serde(rename = "content_filter")]
    ContentFilter,
    #[serde(rename = "ambiguous")]
    Ambiguous,
}

impl Class {
    pub const ALL: [Self; 11] = [
        Self::Connect,
        Self::Timeout,
        Self::RateLimit,
        Self::ServerError,
        Self::ClientError,
        Self::Credential,
        Self::Protocol,
        Self::Cancelled,
        Self::ContextWindow,
        Self::ContentFilter,
        Self::Ambiguous,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Connect => "connect",
            Self::Timeout => "timeout",
            Self::RateLimit => "rate_limit",
            Self::ServerError => "upstream_server",
            Self::ClientError => "upstream_client",
            Self::Credential => "credential",
            Self::Protocol => "protocol",
            Self::Cancelled => "cancelled",
            Self::ContextWindow => "context_window",
            Self::ContentFilter => "content_filter",
            Self::Ambiguous => "ambiguous",
        }
    }

    pub const fn is_failover_eligible(self) -> bool {
        matches!(
            self,
            Self::Connect
                | Self::Timeout
                | Self::RateLimit
                | Self::ServerError
                | Self::Credential
                | Self::ContextWindow
        )
    }

    pub const fn affects_provider_health(self) -> bool {
        matches!(
            self,
            Self::Connect | Self::Timeout | Self::RateLimit | Self::ServerError | Self::Credential
        )
    }
}

impl fmt::Display for Class {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum Acceptance {
    #[serde(rename = "not-sent")]
    NotSent,
    #[serde(rename = "outcome-unknown")]
    Unknown,
    #[serde(rename = "accepted")]
    Accepted,
    #[serde(rename = "terminal")]
    Terminal,
}

impl Acceptance {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::NotSent => "not-sent",
            Self::Unknown => "outcome-unknown",
            Self::Accepted => "accepted",
            Self::Terminal => "terminal",
        }
    }

    pub const fn is_unresolved(self) -> bool {
        matches!(self, Self::Unknown | Self::Accepted)
    }
}

impl fmt::Display for Acceptance {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpstreamError {
    pub code: String,
    pub kind: String,
    pub message: String,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub enum Interruption {
    #[default]
    None,
    Cancelled,
    DeadlineExceeded,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub enum TransportErrorKind {
    #[default]
    None,
    Connect,
    Protocol,
    EventTooLarge,
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "Evidence mirrors Go upstream.Evidence orthogonal transport and delivery flags"
)]
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Evidence {
    pub reached: bool,
    pub status: Option<u16>,
    pub accepted: bool,
    pub settled: bool,
    pub error: Option<UpstreamError>,
    pub committed: bool,
    pub interrupted: Interruption,
    pub transport_error: TransportErrorKind,
}

impl Evidence {
    pub const fn acceptance(&self) -> Acceptance {
        if self.settled {
            return Acceptance::Terminal;
        }
        if let Some(status) = self.status {
            if status >= 500 {
                return Acceptance::Unknown;
            }
            if status != 0 {
                return Acceptance::Terminal;
            }
        }
        if self.accepted {
            return Acceptance::Accepted;
        }
        if self.reached {
            return Acceptance::Unknown;
        }
        Acceptance::NotSent
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Rule {
    pub status: Option<u16>,
    pub code: Option<String>,
    pub kind: Option<String>,
    pub class: Class,
}

impl Rule {
    fn matches(&self, evidence: &Evidence) -> bool {
        if let Some(status) = self.status
            && evidence.status != Some(status)
        {
            return false;
        }
        if let Some(ref code) = self.code
            && !code.is_empty()
            && evidence.error.as_ref().map(|e| e.code.as_str()) != Some(code.as_str())
        {
            return false;
        }
        if let Some(ref kind) = self.kind
            && !kind.is_empty()
            && evidence.error.as_ref().map(|e| e.kind.as_str()) != Some(kind.as_str())
        {
            return false;
        }
        true
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Classifier {
    pub context_window: bool,
    pub at_most_once: bool,
    pub declared: Vec<Rule>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Outcome {
    pub class: Class,
    pub acceptance: Acceptance,
    pub credential_refused: bool,
}

impl Classifier {
    pub fn classify(&self, evidence: &Evidence) -> Outcome {
        let initial_class = self.classify_raw(evidence);
        let acceptance = evidence.acceptance();
        let credential_refused = initial_class == Class::Credential;
        let class = if self.at_most_once
            && acceptance.is_unresolved()
            && initial_class.is_failover_eligible()
        {
            Class::Ambiguous
        } else {
            initial_class
        };
        Outcome {
            class,
            acceptance,
            credential_refused,
        }
    }

    fn classify_raw(&self, evidence: &Evidence) -> Class {
        match evidence.interrupted {
            Interruption::DeadlineExceeded => return Class::Timeout,
            Interruption::Cancelled => return Class::Cancelled,
            Interruption::None => {}
        }
        if let Some(declared_class) = self.declared_match(evidence) {
            return declared_class;
        }
        if let Some(status) = evidence.status.filter(|&code| code != 0) {
            return self.classify_status(status, evidence.error.as_ref());
        }
        if let Some(ref stated) = evidence.error {
            return self.classify_in_band(stated, evidence.committed);
        }
        if evidence.committed {
            return Class::Protocol;
        }
        if matches!(
            evidence.transport_error,
            TransportErrorKind::Protocol | TransportErrorKind::EventTooLarge
        ) {
            return Class::Protocol;
        }
        Class::Connect
    }

    fn declared_match(&self, evidence: &Evidence) -> Option<Class> {
        let has_status = evidence.status.is_some_and(|code| code != 0);
        if !has_status && evidence.error.is_none() {
            return None;
        }
        self.declared
            .iter()
            .find(|rule| rule.matches(evidence))
            .map(|rule| rule.class)
    }

    fn classify_status(&self, status: u16, stated: Option<&UpstreamError>) -> Class {
        match status {
            401 | 403 => Class::Credential,
            429 => Class::RateLimit,
            500.. => Class::ServerError,
            _ if context_rejected(stated) => self.context_class(),
            _ if filter_rejected(stated) => Class::ContentFilter,
            _ => Class::ClientError,
        }
    }

    fn classify_in_band(&self, stated: &UpstreamError, committed: bool) -> Class {
        if context_rejected(Some(stated)) {
            return self.context_class();
        }
        if filter_rejected(Some(stated)) {
            return Class::ContentFilter;
        }
        let folded = fold_code(&format!("{} {}", stated.kind, stated.code));
        if contains_any(
            &folded,
            &[
                "authentication",
                "unauthenticated",
                "invalidapikey",
                "accessdenied",
                "permissiondenied",
            ],
        ) || matches!(stated.code.as_str(), "401" | "403")
        {
            return Class::Credential;
        }
        if contains_any(&folded, &["ratelimit", "resourceexhausted", "throttl"])
            || stated.code == "429"
        {
            return Class::RateLimit;
        }
        if contains_any(&folded, &["timeout", "deadlineexceeded"]) || stated.code == "504" {
            return Class::Timeout;
        }
        if contains_any(
            &folded,
            &[
                "invalidrequest",
                "invalidargument",
                "validationexception",
                "notfound",
            ],
        ) || matches!(stated.code.as_str(), "400" | "404")
        {
            return Class::ClientError;
        }
        if committed {
            Class::Protocol
        } else {
            Class::ServerError
        }
    }

    const fn context_class(&self) -> Class {
        if self.context_window {
            Class::ContextWindow
        } else {
            Class::ClientError
        }
    }
}

const CONTEXT_WINDOW_CODES: &[&str] = &[
    "contextlengthexceeded",
    "contextwindowexceeded",
    "maxcontextlengthexceeded",
    "prompttoolong",
];

const CONTENT_FILTER_CODES: &[&str] = &[
    "contentfilter",
    "contentfiltered",
    "contentpolicyviolation",
    "contentmoderation",
    "responsibleaipolicyviolation",
];

fn fold_code(input: &str) -> String {
    input
        .chars()
        .filter(|c| !matches!(c, '_' | '-' | ' '))
        .flat_map(char::to_lowercase)
        .collect()
}

fn contains_any(haystack: &str, needles: &[&str]) -> bool {
    needles.iter().any(|needle| haystack.contains(needle))
}

fn matches_exact_code(stated: Option<&UpstreamError>, table: &[&str]) -> bool {
    let Some(error) = stated else {
        return false;
    };
    let folded_code = fold_code(&error.code);
    let folded_kind = fold_code(&error.kind);
    table
        .iter()
        .any(|&candidate| candidate == folded_code || candidate == folded_kind)
}

fn context_rejected(stated: Option<&UpstreamError>) -> bool {
    matches_exact_code(stated, CONTEXT_WINDOW_CODES)
}

fn filter_rejected(stated: Option<&UpstreamError>) -> bool {
    matches_exact_code(stated, CONTENT_FILTER_CODES)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn classifies_transport_and_status_failure_classes() {
        let classifier = Classifier {
            context_window: true,
            at_most_once: false,
            declared: Vec::new(),
        };

        let cases = [
            (
                Evidence::default(),
                Class::Connect,
                Acceptance::NotSent,
                false,
            ),
            (
                Evidence {
                    reached: true,
                    interrupted: Interruption::DeadlineExceeded,
                    ..Evidence::default()
                },
                Class::Timeout,
                Acceptance::Unknown,
                false,
            ),
            (
                Evidence {
                    interrupted: Interruption::Cancelled,
                    ..Evidence::default()
                },
                Class::Cancelled,
                Acceptance::NotSent,
                false,
            ),
            (
                Evidence {
                    status: Some(429),
                    ..Evidence::default()
                },
                Class::RateLimit,
                Acceptance::Terminal,
                false,
            ),
            (
                Evidence {
                    status: Some(503),
                    ..Evidence::default()
                },
                Class::ServerError,
                Acceptance::Unknown,
                false,
            ),
            (
                Evidence {
                    status: Some(400),
                    ..Evidence::default()
                },
                Class::ClientError,
                Acceptance::Terminal,
                false,
            ),
            (
                Evidence {
                    status: Some(401),
                    ..Evidence::default()
                },
                Class::Credential,
                Acceptance::Terminal,
                true,
            ),
            (
                Evidence {
                    accepted: true,
                    committed: true,
                    ..Evidence::default()
                },
                Class::Protocol,
                Acceptance::Accepted,
                false,
            ),
        ];

        for (evidence, class, acceptance, credential_refused) in cases {
            assert_eq!(
                classifier.classify(&evidence),
                Outcome {
                    class,
                    acceptance,
                    credential_refused,
                }
            );
        }
    }

    #[test]
    fn classifies_context_window_content_filter_and_ambiguous() {
        let classifier = Classifier {
            context_window: true,
            at_most_once: false,
            declared: Vec::new(),
        };

        assert_eq!(
            classifier.classify(&Evidence {
                status: Some(400),
                error: Some(UpstreamError {
                    code: "context_length_exceeded".to_owned(),
                    kind: String::new(),
                    message: String::new(),
                }),
                ..Evidence::default()
            }),
            Outcome {
                class: Class::ContextWindow,
                acceptance: Acceptance::Terminal,
                credential_refused: false,
            }
        );

        assert_eq!(
            classifier.classify(&Evidence {
                status: Some(400),
                error: Some(UpstreamError {
                    code: String::new(),
                    kind: "content_policy_violation".to_owned(),
                    message: String::new(),
                }),
                ..Evidence::default()
            }),
            Outcome {
                class: Class::ContentFilter,
                acceptance: Acceptance::Terminal,
                credential_refused: false,
            }
        );

        let at_most_once = Classifier {
            context_window: true,
            at_most_once: true,
            declared: Vec::new(),
        };
        assert_eq!(
            at_most_once.classify(&Evidence {
                reached: true,
                status: Some(502),
                ..Evidence::default()
            }),
            Outcome {
                class: Class::Ambiguous,
                acceptance: Acceptance::Unknown,
                credential_refused: false,
            }
        );
    }

    #[test]
    fn at_most_once_preserves_credential_refused_flag_when_ambiguous() {
        let classifier = Classifier {
            context_window: false,
            at_most_once: true,
            declared: Vec::new(),
        };
        let outcome = classifier.classify(&Evidence {
            accepted: true,
            error: Some(UpstreamError {
                code: "invalid_api_key".to_owned(),
                kind: String::new(),
                message: String::new(),
            }),
            ..Evidence::default()
        });
        assert_eq!(outcome.class, Class::Ambiguous);
        assert_eq!(outcome.acceptance, Acceptance::Accepted);
        assert!(outcome.credential_refused);
    }

    #[test]
    fn declared_rules_override_builtin_but_respect_interruption_and_at_most_once() {
        let classifier = Classifier {
            context_window: false,
            at_most_once: true,
            declared: vec![Rule {
                status: Some(400),
                code: Some("overloaded".to_owned()),
                kind: None,
                class: Class::RateLimit,
            }],
        };

        let matched = classifier.classify(&Evidence {
            status: Some(400),
            error: Some(UpstreamError {
                code: "overloaded".to_owned(),
                kind: String::new(),
                message: String::new(),
            }),
            ..Evidence::default()
        });
        assert_eq!(matched.class, Class::RateLimit);
        assert_eq!(matched.acceptance, Acceptance::Terminal);

        let cancelled = classifier.classify(&Evidence {
            status: Some(400),
            interrupted: Interruption::Cancelled,
            error: Some(UpstreamError {
                code: "overloaded".to_owned(),
                kind: String::new(),
                message: String::new(),
            }),
            ..Evidence::default()
        });
        assert_eq!(cancelled.class, Class::Cancelled);
    }

    #[test]
    fn prose_never_triggers_context_window_or_content_filter() {
        let classifier = Classifier {
            context_window: true,
            at_most_once: false,
            declared: Vec::new(),
        };
        let outcome = classifier.classify(&Evidence {
            status: Some(400),
            error: Some(UpstreamError {
                code: "bad_request".to_owned(),
                kind: "invalid_request_error".to_owned(),
                message: "context_length_exceeded and content_filter".to_owned(),
            }),
            ..Evidence::default()
        });
        assert_eq!(outcome.class, Class::ClientError);

        let no_ctx = Classifier {
            context_window: false,
            at_most_once: false,
            declared: Vec::new(),
        };
        let downgraded = no_ctx.classify(&Evidence {
            status: Some(400),
            error: Some(UpstreamError {
                code: "prompt_too_long".to_owned(),
                kind: String::new(),
                message: String::new(),
            }),
            ..Evidence::default()
        });
        assert_eq!(downgraded.class, Class::ClientError);
    }

    #[test]
    fn in_band_classification_and_transport_protocol_errors() {
        let classifier = Classifier::default();
        assert_eq!(
            classifier
                .classify(&Evidence {
                    accepted: true,
                    error: Some(UpstreamError {
                        code: "429".to_owned(),
                        kind: String::new(),
                        message: String::new(),
                    }),
                    ..Evidence::default()
                })
                .class,
            Class::RateLimit
        );
        assert_eq!(
            classifier
                .classify(&Evidence {
                    accepted: true,
                    error: Some(UpstreamError {
                        code: "504".to_owned(),
                        kind: String::new(),
                        message: String::new(),
                    }),
                    ..Evidence::default()
                })
                .class,
            Class::Timeout
        );
        assert_eq!(
            classifier
                .classify(&Evidence {
                    accepted: true,
                    error: Some(UpstreamError {
                        code: "unknown".to_owned(),
                        kind: "server_fault".to_owned(),
                        message: String::new(),
                    }),
                    ..Evidence::default()
                })
                .class,
            Class::ServerError
        );
        assert_eq!(
            classifier
                .classify(&Evidence {
                    accepted: true,
                    committed: true,
                    error: Some(UpstreamError {
                        code: "unknown".to_owned(),
                        kind: "server_fault".to_owned(),
                        message: String::new(),
                    }),
                    ..Evidence::default()
                })
                .class,
            Class::Protocol
        );
        assert_eq!(
            classifier
                .classify(&Evidence {
                    transport_error: TransportErrorKind::EventTooLarge,
                    ..Evidence::default()
                })
                .class,
            Class::Protocol
        );
    }
}
