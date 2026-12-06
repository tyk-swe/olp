use std::collections::BTreeMap;

use chrono::{DateTime, NaiveDate, TimeDelta, Utc};
use rust_decimal::Decimal;
use rust_decimal::RoundingStrategy;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::rates::eval::trim_decimal_string;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ReconcileRange {
    pub start: NaiveDate,
    pub end: NaiveDate,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CaptureRateUnavailableReason {
    NotImported,
    ZeroInvoice,
    CurrencyMismatch,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ImportStatus {
    pub last_error_code: Option<String>,
    pub last_success_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ReconciliationItem {
    pub attributed_cost: String,
    pub capture_rate: Option<String>,
    pub capture_rate_unavailable_reason: Option<CaptureRateUnavailableReason>,
    pub day: NaiveDate,
    pub excluded_caller_attempts: i64,
    pub import: Option<ImportStatus>,
    pub incomplete_attempts: i64,
    pub invoiced_cost: Option<String>,
    pub invoiced_currency: Option<String>,
    pub priced_attempts: i64,
    pub provider_id: Uuid,
    pub provisional: bool,
    pub unpriced_attempts: i64,
    pub unpriced_share: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ReconciliationTotal {
    pub attributed_cost: String,
    pub attributed_cost_covered: String,
    pub capture_rate: Option<String>,
    pub capture_rate_unavailable_reason: Option<CaptureRateUnavailableReason>,
    pub invoiced_cost: Option<String>,
    pub provider_id: Uuid,
    pub unpriced_share: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ReconciliationReport {
    pub start: NaiveDate,
    pub end: NaiveDate,
    pub currency: String,
    pub items: Vec<ReconciliationItem>,
    pub totals: Vec<ReconciliationTotal>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProviderImport {
    pub provider_id: Uuid,
    pub last_success_at: Option<DateTime<Utc>>,
    pub last_error_code: Option<String>,
    pub active: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CoveredDay {
    pub provider_id: Uuid,
    pub day: NaiveDate,
    pub last_success_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct InvoicedDay {
    pub provider_id: Uuid,
    pub day: NaiveDate,
    pub amount: Decimal,
    pub currencies: Vec<String>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct DaySpend {
    pub provider_id: Uuid,
    pub day: NaiveDate,
    pub attributed: Decimal,
    pub priced_attempts: i64,
    pub unpriced_attempts: i64,
    pub incomplete_attempts: i64,
    pub excluded_caller_attempts: i64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProviderDaySpend {
    pub provider_id: String,
    pub day: String,
    pub attributed_cost: String,
    pub priced_attempts: i64,
    pub unpriced_attempts: i64,
    pub incomplete_attempts: i64,
    pub excluded_caller_attempts: i64,
}

#[derive(Debug, Clone)]
pub struct ReconcileInputs {
    pub window: ReconcileRange,
    pub imports: Vec<ProviderImport>,
    pub coverage: Vec<CoveredDay>,
    pub invoiced: Vec<InvoicedDay>,
    pub spend: Vec<DaySpend>,
    pub currency: String,
    pub today: DateTime<Utc>,
}

struct ReconciledDay {
    date: NaiveDate,
    spend: DaySpend,
    covered: bool,
    invoice: InvoicedDay,
    last_success: Option<DateTime<Utc>>,
}

#[derive(Default)]
struct Summary {
    attributed: Decimal,
    attributed_covered: Decimal,
    invoiced: Decimal,
    priced: i64,
    unpriced: i64,
    covered: bool,
    currency_mismatch: bool,
}

pub fn build_reconciliation_report(inputs: ReconcileInputs) -> ReconciliationReport {
    let coverage: BTreeMap<(Uuid, NaiveDate), CoveredDay> = inputs
        .coverage
        .into_iter()
        .map(|c| ((c.provider_id, c.day), c))
        .collect();
    let invoiced: BTreeMap<(Uuid, NaiveDate), InvoicedDay> = inputs
        .invoiced
        .into_iter()
        .map(|i| ((i.provider_id, i.day), i))
        .collect();
    let spend: BTreeMap<(Uuid, NaiveDate), DaySpend> = inputs
        .spend
        .into_iter()
        .map(|s| ((s.provider_id, s.day), s))
        .collect();

    let mut imports = inputs.imports;
    imports.sort_by(|a, b| a.provider_id.as_bytes().cmp(b.provider_id.as_bytes()));

    let mut items = Vec::new();
    let mut totals = Vec::with_capacity(imports.len());
    for imp in imports {
        let mut days = Vec::new();
        let mut date = inputs.window.start;
        while date < inputs.window.end {
            let key = (imp.provider_id, date);
            let s = spend.get(&key).cloned();
            let inv = invoiced.get(&key).cloned();
            let cov = coverage.get(&key);
            if let Some(cov_day) = cov {
                days.push(ReconciledDay {
                    date,
                    spend: s.unwrap_or_default(),
                    covered: true,
                    invoice: inv.unwrap_or_default(),
                    last_success: cov_day.last_success_at,
                });
            } else if s.is_some() || inv.is_some() {
                days.push(ReconciledDay {
                    date,
                    spend: s.unwrap_or_default(),
                    covered: false,
                    invoice: inv.unwrap_or_default(),
                    last_success: imp.last_success_at,
                });
            }
            let Some(next) = date.succ_opt() else {
                break;
            };
            date = next;
        }
        let status = imp.active.then(|| ImportStatus {
            last_error_code: imp.last_error_code.clone(),
            last_success_at: imp.last_success_at,
        });
        for d in &days {
            items.push(build_item(
                imp.provider_id,
                status.clone(),
                d,
                &inputs.currency,
                inputs.today,
            ));
        }
        totals.push(summarize(&days, &inputs.currency).into_total(imp.provider_id));
    }

    ReconciliationReport {
        start: inputs.window.start,
        end: inputs.window.end,
        currency: inputs.currency,
        items,
        totals,
    }
}

fn build_item(
    provider_id: Uuid,
    import: Option<ImportStatus>,
    d: &ReconciledDay,
    currency: &str,
    today: DateTime<Utc>,
) -> ReconciliationItem {
    let (capture_rate, reason) = day_capture_rate(d, currency);
    let invoiced_cost = if !d.covered || d.invoice.currencies.len() > 1 {
        None
    } else {
        Some(trim_decimal_string(d.invoice.amount))
    };
    let invoiced_currency =
        (!d.invoice.currencies.is_empty()).then(|| d.invoice.currencies.join(","));
    let day_start = d.date.and_hms_opt(0, 0, 0).map_or(today, |dt| dt.and_utc());
    let provisional = day_start >= today - TimeDelta::hours(48)
        || d.last_success
            .is_none_or(|ls| ls < day_start + TimeDelta::hours(30));

    ReconciliationItem {
        attributed_cost: trim_decimal_string(d.spend.attributed),
        capture_rate,
        capture_rate_unavailable_reason: reason,
        day: d.date,
        excluded_caller_attempts: d.spend.excluded_caller_attempts,
        import,
        incomplete_attempts: d.spend.incomplete_attempts,
        invoiced_cost,
        invoiced_currency,
        priced_attempts: d.spend.priced_attempts,
        provider_id,
        provisional,
        unpriced_attempts: d.spend.unpriced_attempts,
        unpriced_share: unpriced_share(d.spend.priced_attempts, d.spend.unpriced_attempts),
    }
}

fn day_capture_rate(
    d: &ReconciledDay,
    currency: &str,
) -> (Option<String>, Option<CaptureRateUnavailableReason>) {
    if !d.covered {
        return (None, Some(CaptureRateUnavailableReason::NotImported));
    }
    if d.invoice.amount.is_zero() && d.invoice.currencies.len() < 2 {
        return (None, Some(CaptureRateUnavailableReason::ZeroInvoice));
    }
    if d.invoice.currencies.len() != 1 || d.invoice.currencies[0] != currency {
        return (None, Some(CaptureRateUnavailableReason::CurrencyMismatch));
    }
    (Some(ratio(d.spend.attributed, d.invoice.amount)), None)
}

fn summarize(days: &[ReconciledDay], currency: &str) -> Summary {
    let mut s = Summary::default();
    for d in days {
        s.attributed += d.spend.attributed;
        s.priced += d.spend.priced_attempts;
        s.unpriced += d.spend.unpriced_attempts;
        if !d.covered {
            continue;
        }
        s.covered = true;
        s.attributed_covered += d.spend.attributed;
        let mismatch = !d.invoice.currencies.is_empty()
            && (d.invoice.currencies.len() != 1 || d.invoice.currencies[0] != currency);
        s.currency_mismatch |= mismatch;
        if !s.currency_mismatch {
            s.invoiced += d.invoice.amount;
        }
    }
    s
}

impl Summary {
    fn into_total(self, provider_id: Uuid) -> ReconciliationTotal {
        let (capture_rate, reason) = if !self.covered {
            (None, Some(CaptureRateUnavailableReason::NotImported))
        } else if self.currency_mismatch {
            (None, Some(CaptureRateUnavailableReason::CurrencyMismatch))
        } else if self.invoiced.is_zero() {
            (None, Some(CaptureRateUnavailableReason::ZeroInvoice))
        } else {
            (Some(ratio(self.attributed_covered, self.invoiced)), None)
        };
        let invoiced_cost =
            (self.covered && !self.currency_mismatch).then(|| trim_decimal_string(self.invoiced));
        ReconciliationTotal {
            attributed_cost: trim_decimal_string(self.attributed),
            attributed_cost_covered: trim_decimal_string(self.attributed_covered),
            capture_rate,
            capture_rate_unavailable_reason: reason,
            invoiced_cost,
            provider_id,
            unpriced_share: unpriced_share(self.priced, self.unpriced),
        }
    }
}

pub fn unpriced_share(priced: i64, unpriced: i64) -> Option<String> {
    let total = priced + unpriced;
    if total == 0 {
        return None;
    }
    Some(ratio(Decimal::from(unpriced), Decimal::from(total)))
}

pub fn ratio(numerator: Decimal, denominator: Decimal) -> String {
    let rounded =
        (numerator / denominator).round_dp_with_strategy(6, RoundingStrategy::MidpointAwayFromZero);
    trim_decimal_string(rounded)
}
