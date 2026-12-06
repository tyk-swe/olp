use std::collections::BTreeMap;
use std::sync::Mutex;

use olp_platform::egress::Sensitive;

use crate::abi::LogRecord;

pub const MAX_LOG_TEXT: usize = 2 << 10;
pub const MAX_LOG_ATTRS: usize = 16;
pub const MAX_CALL_LOG: usize = 16 << 10;
pub const RECORD_COST: usize = 64;

#[derive(Debug)]
struct OutputState {
    budget: isize,
    records: Vec<LogRecord>,
}

#[derive(Debug)]
pub struct CallOutput {
    digest: String,
    method: String,
    suppressed: bool,
    sensitive: Sensitive,
    state: Mutex<OutputState>,
}

impl CallOutput {
    pub fn new(
        digest: impl Into<String>,
        method: impl Into<String>,
        secrets: &[String],
        suppressed: bool,
    ) -> Self {
        let mut sensitive = Sensitive::default();
        for secret in secrets {
            sensitive.add(secret);
        }
        let budget = if suppressed {
            0
        } else {
            isize::try_from(MAX_CALL_LOG).unwrap_or(isize::MAX)
        };
        Self {
            digest: digest.into(),
            method: method.into(),
            suppressed,
            sensitive,
            state: Mutex::new(OutputState {
                budget,
                records: Vec::new(),
            }),
        }
    }

    pub fn redact(&self, text: &str) -> String {
        if self.suppressed {
            return "[suppressed]".to_owned();
        }
        self.sensitive.redact(text)
    }

    pub fn record(&self, record: LogRecord) {
        let Ok(mut guard) = self.state.lock() else {
            return;
        };
        if guard.budget <= 0 {
            return;
        }
        let message = self.clip(&record.message);
        let mut cost = RECORD_COST.saturating_add(message.len());
        let mut attrs = BTreeMap::new();
        for (key, value) in record.attrs.into_iter().take(MAX_LOG_ATTRS) {
            let k = self.clip(&key);
            let v = self.clip(&value);
            cost = cost.saturating_add(k.len()).saturating_add(v.len());
            attrs.insert(k, v);
        }
        let cost_signed = isize::try_from(cost).unwrap_or(isize::MAX);
        guard.budget = guard.budget.saturating_sub(cost_signed);
        if guard.budget < 0 {
            tracing::warn!(
                plugin_digest = %self.digest,
                plugin_method = %self.method,
                "plugin log output exceeded its budget; further output is dropped"
            );
            return;
        }
        emit_tracing(&self.digest, &self.method, &record.level, &message);
        guard.records.push(LogRecord {
            level: record.level,
            message,
            attrs,
        });
    }

    pub fn records(&self) -> Vec<LogRecord> {
        self.state
            .lock()
            .map(|guard| guard.records.clone())
            .unwrap_or_default()
    }

    fn clip(&self, text: &str) -> String {
        let redacted = self.redact(text);
        if redacted.len() <= MAX_LOG_TEXT {
            return redacted;
        }
        let mut cut = MAX_LOG_TEXT;
        while cut > 0 && !redacted.is_char_boundary(cut) {
            cut -= 1;
        }
        format!("{}\u{2026}", &redacted[..cut])
    }
}

fn emit_tracing(digest: &str, method: &str, level: &str, message: &str) {
    match level {
        "debug" => tracing::debug!(plugin_digest = %digest, plugin_method = %method, "{message}"),
        "warn" => tracing::warn!(plugin_digest = %digest, plugin_method = %method, "{message}"),
        "error" => tracing::error!(plugin_digest = %digest, plugin_method = %method, "{message}"),
        _ => tracing::info!(plugin_digest = %digest, plugin_method = %method, "{message}"),
    }
}
