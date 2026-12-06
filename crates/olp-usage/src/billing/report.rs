use std::collections::BTreeMap;

use chrono::{Datelike, NaiveDate, TimeDelta, Utc};
use olp_connectors::ConnectorKind;
use olp_domain::pricing;
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

use crate::util::sha256::{hex_lower, sha256};

pub const POLLING_BUCKET_LIMIT: i64 = 31;
pub const MAX_PAGES: usize = 20;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SourceKind {
    OpenaiCosts,
    AnthropicCostReport,
    AwsCur,
    AzureCostManagement,
    GoogleBigquery,
}

impl SourceKind {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::OpenaiCosts => "openai_costs",
            Self::AnthropicCostReport => "anthropic_cost_report",
            Self::AwsCur => "aws_cur",
            Self::AzureCostManagement => "azure_cost_management",
            Self::GoogleBigquery => "google_bigquery",
        }
    }

    pub const fn for_provider_kind(kind: ConnectorKind) -> Option<Self> {
        match kind {
            ConnectorKind::OpenAi => Some(Self::OpenaiCosts),
            ConnectorKind::Anthropic => Some(Self::AnthropicCostReport),
            ConnectorKind::Bedrock => Some(Self::AwsCur),
            ConnectorKind::AzureOpenAi => Some(Self::AzureCostManagement),
            ConnectorKind::VertexAi => Some(Self::GoogleBigquery),
            _ => None,
        }
    }

    pub const fn family(self) -> &'static str {
        match self {
            Self::OpenaiCosts | Self::AnthropicCostReport => "api_key",
            Self::AwsCur => "aws",
            Self::AzureCostManagement => "azure",
            Self::GoogleBigquery => "google",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum FailureCode {
    Endpoint,
    Timeout,
    Network,
    Credential,
    Status,
    Response,
}

impl FailureCode {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Endpoint => "endpoint",
            Self::Timeout => "timeout",
            Self::Network => "network",
            Self::Credential => "credential",
            Self::Status => "status",
            Self::Response => "response",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("[{code:?}] {message}")]
pub struct BillingError {
    pub code: FailureCode,
    pub message: String,
    pub budget_exceeded: bool,
}

impl BillingError {
    pub fn new(code: FailureCode, message: impl Into<String>) -> Self {
        Self {
            code,
            message: message.into(),
            budget_exceeded: false,
        }
    }

    pub fn budget() -> Self {
        Self {
            code: FailureCode::Response,
            message: "import pass budget exceeded".to_owned(),
            budget_exceeded: true,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Window {
    pub from: NaiveDate,
    pub to: NaiveDate,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Revision {
    pub period_start: NaiveDate,
    pub id: String,
    pub ordering_at: chrono::DateTime<Utc>,
    pub replaces: Option<Window>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Period {
    pub days: Days,
    pub revision: Option<Revision>,
}

impl Period {
    pub fn coverage(&self) -> Option<(NaiveDate, NaiveDate)> {
        if let Some(ref rev) = self.revision
            && let Some(ref win) = rev.replaces
        {
            if win.from >= win.to {
                return None;
            }
            let last = win.to.pred_opt()?;
            return Some((win.from, last));
        }
        let days = self.days.dates();
        let first = *days.first()?;
        let last = *days.last()?;
        Some((first, last))
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Line {
    pub item: String,
    pub currency: String,
    pub amount: Decimal,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Days {
    lines: BTreeMap<NaiveDate, BTreeMap<(String, String), Decimal>>,
}

impl Days {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn include(&mut self, date: NaiveDate) {
        self.lines.entry(date).or_default();
    }

    pub fn has(&self, date: NaiveDate) -> bool {
        self.lines.contains_key(&date)
    }

    pub fn add(
        &mut self,
        date: NaiveDate,
        label: &str,
        currency: &str,
        amount: Decimal,
    ) -> Result<(), BillingError> {
        let code = currency_code(currency).ok_or_else(|| {
            BillingError::new(FailureCode::Response, "vendor reported an invalid currency")
        })?;
        let entry = self.lines.entry(date).or_default();
        let key = (line_item(label), code);
        *entry.entry(key).or_insert(Decimal::ZERO) += amount;
        Ok(())
    }

    pub fn size(&self, date: NaiveDate) -> usize {
        self.lines.get(&date).map_or(0, BTreeMap::len)
    }

    pub fn line_count(&self) -> usize {
        self.lines.values().map(BTreeMap::len).sum()
    }

    pub fn dates(&self) -> Vec<NaiveDate> {
        self.lines.keys().copied().collect()
    }

    pub fn lines_for(&self, date: NaiveDate) -> Vec<Line> {
        self.lines
            .get(&date)
            .map(|map| {
                map.iter()
                    .map(|((item, currency), &amount)| Line {
                        item: item.clone(),
                        currency: currency.clone(),
                        amount,
                    })
                    .collect()
            })
            .unwrap_or_default()
    }
}

pub fn currency_code(currency: &str) -> Option<String> {
    let code = currency.to_ascii_uppercase();
    (currency.len() == 3 && pricing::valid_currency(&code)).then_some(code)
}

pub fn line_item(label: &str) -> String {
    let source = if label.is_empty() {
        "unspecified"
    } else {
        label
    };
    let chars: Vec<char> = source.chars().collect();
    if chars.len() <= 256 {
        return source.to_owned();
    }
    let prefix: String = chars[..191].iter().collect();
    let digest = hex_lower(&sha256(label.as_bytes()));
    format!("{prefix}-{digest}")
}

pub fn decimal_value(raw: Option<&RawValue>) -> Result<Decimal, BillingError> {
    let Some(raw) = raw else {
        return Err(BillingError::new(
            FailureCode::Response,
            "amount is missing",
        ));
    };
    let text = raw.get().trim();
    if text.is_empty() || text == "null" {
        return Err(BillingError::new(
            FailureCode::Response,
            "amount is missing",
        ));
    }
    let unquoted = if let Ok(s) = serde_json::from_str::<String>(text) {
        s
    } else {
        text.to_owned()
    };
    unquoted
        .parse::<Decimal>()
        .map_err(|err| BillingError::new(FailureCode::Response, format!("invalid decimal: {err}")))
}

pub fn polling_window(
    today: NaiveDate,
    imported_through: Option<NaiveDate>,
) -> (NaiveDate, NaiveDate) {
    let start = match imported_through {
        None => today - TimeDelta::days(30),
        Some(through) => through.min(today - TimeDelta::days(7)),
    };
    (start, today)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Resume {
    pub period: NaiveDate,
    pub remaining: usize,
}

pub fn month_start(date: NaiveDate) -> NaiveDate {
    NaiveDate::from_ymd_opt(date.year(), date.month(), 1).unwrap_or(date)
}

pub fn prev_month(date: NaiveDate) -> NaiveDate {
    let (year, month) = if date.month() == 1 {
        (date.year() - 1, 12)
    } else {
        (date.year(), date.month() - 1)
    };
    NaiveDate::from_ymd_opt(year, month, 1).unwrap_or(date)
}

pub fn next_month(date: NaiveDate) -> NaiveDate {
    let (year, month) = if date.month() == 12 {
        (date.year() + 1, 1)
    } else {
        (date.year(), date.month() + 1)
    };
    NaiveDate::from_ymd_opt(year, month, 1).unwrap_or(date)
}

pub fn pending_months(
    today: NaiveDate,
    earliest: NaiveDate,
    completed: &[NaiveDate],
) -> Vec<NaiveDate> {
    let first = month_start(earliest);
    let mut month = month_start(today);
    let mut out = Vec::new();
    while month >= first {
        if !completed.contains(&month) {
            out.push(month);
        }
        let next = prev_month(month);
        if next >= month {
            break;
        }
        month = next;
    }
    out
}

pub fn month_order(
    months: &[NaiveDate],
    resume: Option<Resume>,
    failures: usize,
) -> Vec<NaiveDate> {
    if months.is_empty() {
        return Vec::new();
    }
    if let Some(res) = resume
        && let Some(idx) = months.iter().position(|&m| m == res.period)
    {
        let mut rotated = Vec::with_capacity(months.len());
        rotated.extend_from_slice(&months[idx..]);
        rotated.extend_from_slice(&months[..idx]);
        rotated.truncate(res.remaining.min(months.len()));
        return rotated;
    }
    let start = failures % months.len();
    let mut rotated = Vec::with_capacity(months.len());
    rotated.extend_from_slice(&months[start..]);
    rotated.extend_from_slice(&months[..start]);
    rotated
}

pub fn walk_months<F>(
    months: &[NaiveDate],
    resume: Option<Resume>,
    failures: usize,
    limit: usize,
    mut read: F,
) -> Result<Option<Resume>, BillingError>
where
    F: FnMut(NaiveDate) -> Result<(), BillingError>,
{
    let order = month_order(months, resume, failures);
    let mut first_failure: Option<BillingError> = None;
    for (index, &month) in order.iter().enumerate() {
        let res = if index >= limit {
            Err(BillingError::budget())
        } else {
            read(month)
        };
        match res {
            Err(err) if err.budget_exceeded && index > 0 && first_failure.is_none() => {
                return Ok(Some(Resume {
                    period: month,
                    remaining: order.len() - index,
                }));
            }
            Err(err) if first_failure.is_none() => {
                first_failure = Some(err);
            }
            Ok(()) | Err(_) => {}
        }
    }
    match first_failure {
        Some(err) => Err(err),
        None => Ok(None),
    }
}
