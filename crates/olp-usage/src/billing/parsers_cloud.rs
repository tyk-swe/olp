use std::collections::HashMap;
use std::io::Read;

use chrono::{DateTime, NaiveDate, Utc};
use flate2::read::GzDecoder;
use rust_decimal::Decimal;
use serde::Deserialize;

use crate::util::csv::CsvReader;
use crate::util::sha256::sha256;

use super::parsers_scopes::{AwsScope, AzureScope};
use super::report::{BillingError, Days, FailureCode};

const AWS_MAX_ROWS: usize = 2_000_000;
const AWS_MAX_KEYS: usize = 100_000;
const AWS_MAX_FILES: usize = 1_000;
const AWS_SKIPPED_LINE_TYPES: &[&str] = &[
    "Tax",
    "SavingsPlanNegation",
    "SavingsPlanRecurringFee",
    "SavingsPlanUpfrontFee",
    "RIFee",
    "Fee",
];
const AWS_REQUIRED_COLUMNS: &[&str] = &[
    "bill/PayerAccountId",
    "lineItem/UsageAccountId",
    "lineItem/ProductCode",
    "lineItem/UsageStartDate",
    "lineItem/LineItemType",
    "lineItem/UsageType",
    "lineItem/Operation",
    "product/sku",
    "lineItem/CurrencyCode",
    "lineItem/UnblendedCost",
];

const AZURE_REQUIRED_COLUMNS: &[&str] = &[
    "date",
    "subscriptionid",
    "metercategory",
    "metersubcategory",
    "meterid",
    "chargetype",
    "billingcurrency",
    "costinbillingcurrency",
];

#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AwsManifest {
    pub assembly_id: String,
    pub billing_period: AwsBillingPeriod,
    #[serde(default)]
    pub report_keys: Vec<String>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct AwsBillingPeriod {
    pub start: String,
    pub end: String,
}

pub fn parse_aws_manifest(raw: &[u8], delivery_key: &str) -> Result<AwsManifest, BillingError> {
    let manifest: AwsManifest = serde_json::from_slice(raw)
        .map_err(|_| BillingError::new(FailureCode::Response, "invalid AWS manifest"))?;
    if manifest.assembly_id.is_empty()
        || manifest.assembly_id.len() > 256
        || manifest.report_keys.is_empty()
        || manifest.report_keys.len() > AWS_MAX_FILES
    {
        return Err(BillingError::new(
            FailureCode::Response,
            "invalid AWS manifest",
        ));
    }
    let dir = delivery_key.rsplit_once('/').map_or("", |(d, _)| d);
    let assembly_dir = dir.rsplit_once('/').map_or(dir, |(_, base)| base);
    if assembly_dir != manifest.assembly_id {
        return Err(BillingError::new(
            FailureCode::Response,
            "AWS assembly does not match manifest",
        ));
    }
    let dir_prefix = format!("{dir}/");
    for key in &manifest.report_keys {
        let Some(rest) = key.strip_prefix(&dir_prefix) else {
            return Err(BillingError::new(
                FailureCode::Response,
                "AWS delivery must use compressed CSV",
            ));
        };
        if rest.contains('/') || (!key.ends_with(".csv.gz") && !key.ends_with(".csv.zip")) {
            return Err(BillingError::new(
                FailureCode::Response,
                "AWS delivery must use compressed CSV",
            ));
        }
    }
    Ok(manifest)
}

pub fn parse_aws_cur_gzip<R: Read>(
    input: R,
    scope: &AwsScope,
    days: &mut Days,
) -> Result<usize, BillingError> {
    parse_aws_cur_csv(GzDecoder::new(input), scope, days)
}

pub fn parse_aws_cur_csv<R: Read>(
    input: R,
    scope: &AwsScope,
    days: &mut Days,
) -> Result<usize, BillingError> {
    let mut reader = CsvReader::new(input);
    let header = reader
        .read_record()
        .map_err(|err| BillingError::new(FailureCode::Response, err.to_string()))?
        .ok_or_else(|| BillingError::new(FailureCode::Response, "AWS CSV is empty"))?;
    let columns: HashMap<String, usize> = header
        .into_iter()
        .enumerate()
        .map(|(i, name)| (name, i))
        .collect();
    if AWS_REQUIRED_COLUMNS
        .iter()
        .any(|col| !columns.contains_key(*col))
    {
        return Err(BillingError::new(
            FailureCode::Response,
            "AWS CSV is missing a required column",
        ));
    }
    let mut row_count = 0_usize;
    let mut key_count = 0_usize;
    let mut seen: HashMap<[u8; 32], [u8; 32]> = HashMap::new();
    while let Some(record) = reader
        .read_record()
        .map_err(|err| BillingError::new(FailureCode::Response, err.to_string()))?
    {
        row_count += 1;
        if row_count > AWS_MAX_ROWS {
            return Err(BillingError::new(
                FailureCode::Response,
                "AWS report exceeds row cap",
            ));
        }
        process_aws_row(&columns, &record, scope, days, &mut seen, &mut key_count)?;
    }
    Ok(row_count)
}

fn process_aws_row(
    columns: &HashMap<String, usize>,
    record: &[String],
    scope: &AwsScope,
    days: &mut Days,
    seen: &mut HashMap<[u8; 32], [u8; 32]>,
    key_count: &mut usize,
) -> Result<(), BillingError> {
    let field = |name: &str| -> &str {
        columns
            .get(name)
            .and_then(|&i| record.get(i))
            .map_or("", String::as_str)
    };
    if field("bill/PayerAccountId") != scope.payer_account_id {
        return Err(BillingError::new(
            FailureCode::Response,
            "AWS payer account does not match scope",
        ));
    }
    let service = field("lineItem/ProductCode");
    let kind = field("lineItem/LineItemType");
    if (!scope.linked_account_ids.is_empty()
        && !scope
            .linked_account_ids
            .iter()
            .any(|id| id == field("lineItem/UsageAccountId")))
        || (service != "AmazonBedrock" && service != "AmazonBedrockService")
    {
        return Ok(());
    }
    let line_id = field("identity/LineItemId");
    if !line_id.is_empty() {
        let interval = field("identity/TimeInterval");
        let ts = if interval.is_empty() {
            field("lineItem/UsageStartDate")
        } else {
            interval
        };
        let id_hash = sha256(format!("{line_id}\x00{ts}\x00{}", field("bill/BillType")).as_bytes());
        let content_hash = sha256(record.join("\x00").as_bytes());
        if let Some(&prev) = seen.get(&id_hash) {
            if prev != content_hash {
                return Err(BillingError::new(
                    FailureCode::Response,
                    "conflicting AWS line identity",
                ));
            }
            return Ok(());
        }
        seen.insert(id_hash, content_hash);
    }
    if AWS_SKIPPED_LINE_TYPES.contains(&kind) {
        return Ok(());
    }
    let stamp = DateTime::parse_from_rfc3339(field("lineItem/UsageStartDate"))
        .map_err(|_| BillingError::new(FailureCode::Response, "invalid AWS usage start date"))?
        .with_timezone(&Utc)
        .date_naive();
    if !days.has(stamp) {
        return Ok(());
    }
    let amount_col = match kind {
        "DiscountedUsage" => "reservation/EffectiveCost",
        "SavingsPlanCoveredUsage" => "savingsPlan/SavingsPlanEffectiveCost",
        _ => "lineItem/UnblendedCost",
    };
    if !columns.contains_key(amount_col) {
        return Err(BillingError::new(
            FailureCode::Response,
            "missing AWS effective cost",
        ));
    }
    let amount: Decimal = field(amount_col)
        .parse()
        .map_err(|_| BillingError::new(FailureCode::Response, "invalid AWS cost amount"))?;
    let label = format!(
        "{service} | {kind} | {} | {} | {}",
        field("lineItem/UsageType"),
        field("lineItem/Operation"),
        field("product/sku")
    );
    let before = days.size(stamp);
    days.add(stamp, &label, field("lineItem/CurrencyCode"), amount)?;
    *key_count += days.size(stamp).saturating_sub(before);
    if *key_count > AWS_MAX_KEYS {
        return Err(BillingError::new(
            FailureCode::Response,
            "AWS report exceeds aggregation cap",
        ));
    }
    Ok(())
}

#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AzureManifest {
    pub byte_count: i64,
    pub blob_count: usize,
    pub data_row_count: i64,
    pub export_config: AzureExportConfig,
    pub delivery_config: AzureDeliveryConfig,
    pub run_info: AzureRunInfo,
    #[serde(default)]
    pub blobs: Vec<AzureBlob>,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AzureExportConfig {
    pub export_name: String,
    pub resource_id: String,
    #[serde(rename = "type")]
    pub export_type: String,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AzureDeliveryConfig {
    pub file_format: String,
    pub compression_mode: String,
    #[serde(default)]
    pub container_uri: String,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AzureRunInfo {
    pub submitted_time: String,
    pub run_id: String,
    pub start_date: String,
    pub end_date: String,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AzureBlob {
    pub blob_name: String,
    pub byte_count: i64,
    pub data_row_count: i64,
}

pub fn parse_azure_manifest(raw: &[u8], scope: &AzureScope) -> Result<AzureManifest, BillingError> {
    let manifest: AzureManifest = serde_json::from_slice(raw)
        .map_err(|_| BillingError::new(FailureCode::Response, "invalid Azure manifest"))?;
    let expected_res = format!(
        "{}/providers/Microsoft.CostManagement/exports/{}",
        scope.billing_scope.trim_end_matches('/'),
        scope.export_name
    );
    if !manifest
        .export_config
        .resource_id
        .eq_ignore_ascii_case(&expected_res)
        || !manifest
            .export_config
            .export_name
            .eq_ignore_ascii_case(&scope.export_name)
        || !manifest
            .export_config
            .export_type
            .eq_ignore_ascii_case("AmortizedCost")
        || !manifest
            .delivery_config
            .file_format
            .eq_ignore_ascii_case("Csv")
        || (!manifest
            .delivery_config
            .compression_mode
            .eq_ignore_ascii_case("None")
            && !manifest
                .delivery_config
                .compression_mode
                .eq_ignore_ascii_case("Gzip"))
        || manifest.run_info.run_id.is_empty()
        || manifest.blob_count != manifest.blobs.len()
    {
        return Err(BillingError::new(
            FailureCode::Response,
            "invalid or unsupported Azure export manifest",
        ));
    }
    let total_bytes: i64 = manifest.blobs.iter().map(|b| b.byte_count).sum();
    let total_rows: i64 = manifest.blobs.iter().map(|b| b.data_row_count).sum();
    if total_bytes != manifest.byte_count || total_rows != manifest.data_row_count {
        return Err(BillingError::new(
            FailureCode::Response,
            "export counts do not match",
        ));
    }
    Ok(manifest)
}

pub fn parse_azure_gzip<R: Read>(
    input: R,
    scope: &AzureScope,
    days: &mut Days,
) -> Result<i64, BillingError> {
    parse_azure_csv(GzDecoder::new(input), scope, days)
}

pub fn parse_azure_csv<R: Read>(
    input: R,
    scope: &AzureScope,
    days: &mut Days,
) -> Result<i64, BillingError> {
    let mut reader = CsvReader::new(input);
    let header = reader
        .read_record()
        .map_err(|err| BillingError::new(FailureCode::Response, err.to_string()))?
        .ok_or_else(|| BillingError::new(FailureCode::Response, "Azure CSV is empty"))?;
    let mut fields: HashMap<String, usize> = HashMap::with_capacity(header.len());
    for (idx, name) in header.into_iter().enumerate() {
        let key = name
            .trim_start_matches('\u{feff}')
            .trim()
            .to_ascii_lowercase();
        if fields.insert(key, idx).is_some() {
            return Err(BillingError::new(
                FailureCode::Response,
                "duplicate export column",
            ));
        }
    }
    if let Some(&idx) = fields.get("billingcurrencycode") {
        fields.insert("billingcurrency".to_owned(), idx);
    }
    if AZURE_REQUIRED_COLUMNS
        .iter()
        .any(|col| !fields.contains_key(*col))
    {
        return Err(BillingError::new(
            FailureCode::Response,
            "required export column missing",
        ));
    }
    let mut count = 0_i64;
    while let Some(row) = reader
        .read_record()
        .map_err(|err| BillingError::new(FailureCode::Response, err.to_string()))?
    {
        count += 1;
        let get = |name: &str| row[fields[name]].as_str();
        let category = get("metercategory");
        let subcategory = get("metersubcategory");
        if !category.eq_ignore_ascii_case("Cognitive Services")
            || (!subcategory.eq_ignore_ascii_case("Azure Open AI")
                && !subcategory.eq_ignore_ascii_case("Azure Open AI Reservation"))
            || (!scope.subscription_ids.is_empty()
                && !scope
                    .subscription_ids
                    .iter()
                    .any(|s| s.eq_ignore_ascii_case(get("subscriptionid"))))
            || get("chargetype").eq_ignore_ascii_case("Tax")
        {
            continue;
        }
        let date = parse_azure_date(get("date"))?;
        if !days.has(date) {
            continue;
        }
        if get("meterid").is_empty() {
            return Err(BillingError::new(
                FailureCode::Response,
                "invalid Azure meter",
            ));
        }
        let amount: Decimal = get("costinbillingcurrency")
            .parse()
            .map_err(|_| BillingError::new(FailureCode::Response, "invalid Azure billing cost"))?;
        let label = format!("Azure OpenAI / {} / {}", get("meterid"), get("chargetype"));
        days.add(date, &label, get("billingcurrency"), amount)?;
    }
    Ok(count)
}

fn parse_azure_date(value: &str) -> Result<NaiveDate, BillingError> {
    if let Ok(dt) = DateTime::parse_from_rfc3339(value) {
        return Ok(dt.with_timezone(&Utc).date_naive());
    }
    for fmt in ["%Y-%m-%dT%H:%M:%S", "%Y-%m-%d", "%m/%d/%Y"] {
        if let Ok(d) = NaiveDate::parse_from_str(value, fmt) {
            return Ok(d);
        }
    }
    Err(BillingError::new(
        FailureCode::Response,
        "invalid Azure date",
    ))
}
