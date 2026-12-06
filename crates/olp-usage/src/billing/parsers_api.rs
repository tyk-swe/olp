use chrono::{DateTime, NaiveDate, Utc};
use rust_decimal::Decimal;
use serde::Deserialize;
use serde_json::value::RawValue;

use super::report::{BillingError, Days, FailureCode, decimal_value};

pub const GOOGLE_VERTEX_SERVICE_ID: &str = "C7E2-9256-1C43";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PageCursor {
    pub has_more: bool,
    pub next_page: Option<String>,
}

#[derive(Deserialize)]
struct OpenAiCostsPage {
    #[serde(default)]
    has_more: bool,
    #[serde(default)]
    next_page: Option<String>,
    #[serde(default)]
    data: Vec<OpenAiBucket>,
}

#[derive(Deserialize)]
struct OpenAiBucket {
    start_time: i64,
    #[serde(default)]
    results: Vec<OpenAiResult>,
}

#[derive(Deserialize)]
struct OpenAiResult {
    amount: OpenAiAmount,
    #[serde(default)]
    line_item: Option<String>,
}

#[derive(Deserialize)]
struct OpenAiAmount {
    value: Option<Box<RawValue>>,
    #[serde(default)]
    currency: Option<String>,
}

pub fn parse_openai_costs_page(raw: &[u8], days: &mut Days) -> Result<PageCursor, BillingError> {
    let page: OpenAiCostsPage = serde_json::from_slice(raw).map_err(|err| {
        BillingError::new(FailureCode::Response, format!("decode OpenAI costs: {err}"))
    })?;
    for bucket in page.data {
        let day = DateTime::from_timestamp(bucket.start_time, 0)
            .ok_or_else(|| BillingError::new(FailureCode::Response, "invalid bucket start_time"))?
            .date_naive();
        days.include(day);
        for result in bucket.results {
            let amount = decimal_value(result.amount.value.as_deref())?;
            let label = result.line_item.as_deref().unwrap_or("");
            let currency = result.amount.currency.as_deref().unwrap_or("");
            days.add(day, label, currency, amount)?;
        }
    }
    Ok(PageCursor {
        has_more: page.has_more,
        next_page: page.next_page.filter(|s| !s.is_empty()),
    })
}

#[derive(Deserialize)]
struct AnthropicCostPage {
    #[serde(default)]
    has_more: bool,
    #[serde(default)]
    next_page: Option<String>,
    #[serde(default)]
    data: Vec<AnthropicBucket>,
}

#[derive(Deserialize)]
struct AnthropicBucket {
    starting_at: String,
    #[serde(default)]
    results: Vec<AnthropicResult>,
}

#[derive(Deserialize)]
struct AnthropicResult {
    amount: Option<Box<RawValue>>,
    #[serde(default)]
    currency: Option<String>,
    #[serde(default)]
    cost_type: Option<String>,
    #[serde(default)]
    description: Option<String>,
    #[serde(default)]
    workspace_id: Option<String>,
}

pub fn parse_anthropic_cost_page(
    raw: &[u8],
    workspace_filter: &[String],
    days: &mut Days,
) -> Result<PageCursor, BillingError> {
    let page: AnthropicCostPage = serde_json::from_slice(raw).map_err(|err| {
        BillingError::new(
            FailureCode::Response,
            format!("decode Anthropic cost report: {err}"),
        )
    })?;
    for bucket in page.data {
        let date_str = bucket.starting_at.get(..10).unwrap_or(&bucket.starting_at);
        let day = NaiveDate::parse_from_str(date_str, "%Y-%m-%d").map_err(|_| {
            BillingError::new(FailureCode::Response, "bucket has no starting_at day")
        })?;
        days.include(day);
        for result in bucket.results {
            let workspace = result
                .workspace_id
                .as_deref()
                .filter(|s| !s.is_empty())
                .unwrap_or("default");
            if !workspace_filter.is_empty() && !workspace_filter.iter().any(|w| w == workspace) {
                continue;
            }
            let cents = decimal_value(result.amount.as_deref())?;
            let dollars = cents / Decimal::from(100);
            let label = result
                .description
                .as_deref()
                .filter(|s| !s.is_empty())
                .or(result.cost_type.as_deref())
                .unwrap_or("");
            let currency = result.currency.as_deref().unwrap_or("");
            days.add(day, label, currency, dollars)?;
        }
    }
    Ok(PageCursor {
        has_more: page.has_more,
        next_page: page.next_page.filter(|s| !s.is_empty()),
    })
}

#[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
pub struct GoogleRow {
    pub day: String,
    pub service: String,
    pub sku: String,
    pub currency: String,
    pub amount: String,
    pub kind: String,
    pub revision: String,
}

impl GoogleRow {
    fn evidence_only(&self) -> bool {
        self.kind.is_empty()
            && self.service.is_empty()
            && self.sku.is_empty()
            && self.currency.is_empty()
            && self.amount.is_empty()
    }
}

pub fn parse_google_watermark(rows: &[GoogleRow]) -> Result<DateTime<Utc>, BillingError> {
    let first_row = rows.first().ok_or_else(|| {
        BillingError::new(FailureCode::Response, "Google query omitted its revision")
    })?;
    let first = DateTime::parse_from_rfc3339(&first_row.revision)
        .map_err(|_| {
            BillingError::new(FailureCode::Status, "Google export has no valid watermark")
        })?
        .with_timezone(&Utc);
    for row in rows {
        let observed = DateTime::parse_from_rfc3339(&row.revision)
            .map_err(|_| {
                BillingError::new(FailureCode::Status, "Google export has no valid watermark")
            })?
            .with_timezone(&Utc);
        if observed != first {
            return Err(BillingError::new(
                FailureCode::Response,
                "Google query returned inconsistent watermarks",
            ));
        }
    }
    Ok(first)
}

pub fn parse_google_days(
    rows: &[GoogleRow],
    start: NaiveDate,
    end: NaiveDate,
    watermark_day: NaiveDate,
) -> Result<Days, BillingError> {
    let mut days = Days::new();
    for row in rows {
        if row.evidence_only() && row.day.is_empty() {
            continue;
        }
        let usage = NaiveDate::parse_from_str(&row.day, "%Y-%m-%d")
            .map_err(|_| BillingError::new(FailureCode::Response, "invalid Google coverage day"))?;
        if usage >= watermark_day || (row.evidence_only() && (usage < start || usage >= end)) {
            return Err(BillingError::new(
                FailureCode::Response,
                "invalid Google coverage day",
            ));
        }
        if row.evidence_only() {
            days.include(usage);
            continue;
        }
        if usage < start
            || usage >= end
            || row.service != GOOGLE_VERTEX_SERVICE_ID
            || row.sku.is_empty()
        {
            return Err(BillingError::new(
                FailureCode::Response,
                "invalid Google query dimensions",
            ));
        }
        let amount: Decimal = row
            .amount
            .parse()
            .map_err(|_| BillingError::new(FailureCode::Response, "invalid Google query amount"))?;
        if !matches!(row.kind.as_str(), "cost" | "adjustment" | "rounding error")
            && !row.kind.starts_with("credit/")
        {
            return Err(BillingError::new(
                FailureCode::Response,
                "invalid Google query line kind",
            ));
        }
        let label = if row.kind == "cost" {
            format!("{}/{}", row.service, row.sku)
        } else {
            format!("{}/{}/{}", row.service, row.sku, row.kind)
        };
        days.add(usage, &label, &row.currency, amount)?;
    }
    Ok(days)
}
