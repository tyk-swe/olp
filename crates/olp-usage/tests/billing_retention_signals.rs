use std::io::Write;
use std::path::PathBuf;

use chrono::{DateTime, NaiveDate, TimeZone, Utc};
use flate2::Compression;
use flate2::write::GzEncoder;
use olp_usage::billing::parsers::{
    AwsScope, AzureScope, GOOGLE_VERTEX_SERVICE_ID, GoogleRow, parse_anthropic_cost_page,
    parse_anthropic_scope, parse_aws_cur_csv, parse_aws_cur_gzip, parse_aws_manifest,
    parse_aws_scope, parse_azure_csv, parse_azure_gzip, parse_azure_manifest, parse_azure_scope,
    parse_google_days, parse_google_scope, parse_google_watermark, parse_openai_costs_page,
    parse_openai_scope, validate_api_key,
};
use olp_usage::billing::reconcile::{
    CoveredDay, DaySpend, InvoicedDay, ProviderImport, ReconcileInputs, ReconcileRange,
    build_reconciliation_report,
};
use olp_usage::billing::report::{
    BillingError, Days, Resume, line_item, month_order, pending_months, polling_window, walk_months,
};
use olp_usage::rates::{Price, RoutingCardRevision, RoutingDiscount, RoutingPrice};
use olp_usage::retention::{compute_cutoffs, validate_retention_days};
use olp_usage::signals::{Inputs, Performance, RoutingRateCard};
use rust_decimal::Decimal;
use uuid::Uuid;

type TestResult = Result<(), Box<dyn std::error::Error>>;

fn utc(y: i32, m: u32, d: u32, h: u32, min: u32) -> DateTime<Utc> {
    Utc.with_ymd_and_hms(y, m, d, h, min, 0)
        .single()
        .unwrap_or_else(Utc::now)
}

fn date(y: i32, m: u32, d: u32) -> NaiveDate {
    NaiveDate::from_ymd_opt(y, m, d).unwrap_or(NaiveDate::MIN)
}

#[test]
fn openai_and_anthropic_golden_billing_fixtures() -> TestResult {
    let dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../internal/usage/billing/source/testdata");

    // OpenAI pages 1 + 2
    let mut openai_days = Days::new();
    let p1 = std::fs::read(dir.join("openai_costs_page1.json"))?;
    let p2 = std::fs::read(dir.join("openai_costs_page2.json"))?;
    let c1 = parse_openai_costs_page(&p1, &mut openai_days)?;
    assert!(c1.has_more);
    assert_eq!(c1.next_page.as_deref(), Some("page-2-token"));
    let c2 = parse_openai_costs_page(&p2, &mut openai_days)?;
    assert!(!c2.has_more);
    assert_eq!(c2.next_page, None);

    assert_eq!(openai_days.dates().len(), 3);
    let d1 = date(2025, 9, 29);
    let d2 = date(2025, 9, 30);
    let d3 = date(2025, 10, 1);
    assert!(openai_days.has(d2));
    assert_eq!(openai_days.lines_for(d2).len(), 0);

    let day1_sum: Decimal = openai_days.lines_for(d1).iter().map(|l| l.amount).sum();
    assert_eq!(day1_sum.to_string(), "1239.8678901234");
    let day3_sum: Decimal = openai_days.lines_for(d3).iter().map(|l| l.amount).sum();
    assert_eq!(day3_sum.to_string(), "0.0005000001");

    // Anthropic pages 1 + 2 (amounts are USD cents shifted by -2 to dollars)
    let mut anth_days = Days::new();
    let ap1 = std::fs::read(dir.join("anthropic_cost_report_page1.json"))?;
    let ap2 = std::fs::read(dir.join("anthropic_cost_report_page2.json"))?;
    let ac1 = parse_anthropic_cost_page(&ap1, &[], &mut anth_days)?;
    assert!(ac1.has_more);
    let ac2 = parse_anthropic_cost_page(&ap2, &[], &mut anth_days)?;
    assert!(!ac2.has_more);
    assert_eq!(anth_days.dates().len(), 3);

    let oct1 = date(2025, 10, 1);
    let oct3 = date(2025, 10, 3);
    // (123.45 + 67.89 + 10.00 + 0.01 + 123456.78901234) / 100 = 1236.5813901234
    let anth_oct1: Decimal = anth_days.lines_for(oct1).iter().map(|l| l.amount).sum();
    assert_eq!(anth_oct1.to_string(), "1236.5813901234");
    // (0.10 + 1.00) / 100 = 0.0110 -> 0.011
    let anth_oct3: Decimal = anth_days.lines_for(oct3).iter().map(|l| l.amount).sum();
    assert_eq!(anth_oct3.normalize().to_string(), "0.011");

    // Workspace filtering picks only default + wrkspc_alpha01
    let mut filtered = Days::new();
    let _ = parse_anthropic_cost_page(
        &ap1,
        &["default".to_owned(), "wrkspc_alpha01".to_owned()],
        &mut filtered,
    )?;
    // Excludes wrkspc_beta02 (67.89 cents = 0.6789)
    let filtered_oct1: Decimal = filtered.lines_for(oct1).iter().map(|l| l.amount).sum();
    assert_eq!(filtered_oct1.to_string(), "1235.9024901234");
    Ok(())
}

#[test]
fn aws_cur_parser_and_manifest() -> TestResult {
    validate_api_key("sk-admin-12345678901234567890")?;
    assert!(validate_api_key("short").is_err());
    assert!(parse_openai_scope(br#"{"project_ids":["proj_abc123"]}"#).is_ok());
    assert!(parse_anthropic_scope(br#"{"workspace_ids":["default","wrkspc_a1"]}"#).is_ok());

    let aws_scope: AwsScope = parse_aws_scope(
        br#"{"payer_account_id":"123456789012","bucket":"my-cur-bucket","report_prefix":"cur/report","region":"us-east-1"}"#,
    )?;
    let aws_manifest = br#"{
        "assemblyId":"asm-1",
        "billingPeriod":{"start":"20251001T000000.000Z","end":"20251101T000000.000Z"},
        "reportKeys":["cur/report/20251001-20251101/asm-1/part-01.csv.gz"]
    }"#;
    let parsed_manifest = parse_aws_manifest(
        aws_manifest,
        "cur/report/20251001-20251101/asm-1/report-Manifest.json",
    )?;
    assert_eq!(parsed_manifest.assembly_id, "asm-1");
    assert!(parse_aws_manifest(aws_manifest, "cur/report/wrong/report-Manifest.json").is_err());

    let aws_csv = "\
identity/LineItemId,identity/TimeInterval,bill/BillType,bill/PayerAccountId,lineItem/UsageAccountId,lineItem/ProductCode,lineItem/UsageStartDate,lineItem/LineItemType,lineItem/UsageType,lineItem/Operation,product/sku,lineItem/CurrencyCode,lineItem/UnblendedCost,savingsPlan/SavingsPlanEffectiveCost\n\
id-1,2025-10-01/2025-10-02,Anniversary,123456789012,123456789012,AmazonBedrock,2025-10-01T00:00:00Z,Usage,USE1-InputTokens,InvokeModel,SKU1,USD,1.25,0\n\
id-1,2025-10-01/2025-10-02,Anniversary,123456789012,123456789012,AmazonBedrock,2025-10-01T00:00:00Z,Usage,USE1-InputTokens,InvokeModel,SKU1,USD,1.25,0\n\
id-2,2025-10-01/2025-10-02,Anniversary,123456789012,123456789012,AmazonBedrock,2025-10-01T00:00:00Z,SavingsPlanCoveredUsage,USE1-OutputTokens,InvokeModel,SKU2,USD,5.00,3.50\n\
id-3,2025-10-01/2025-10-02,Anniversary,123456789012,123456789012,AmazonBedrock,2025-10-01T00:00:00Z,Tax,USE1-Tax,Tax,SKU3,USD,0.50,0\n\
id-4,2025-10-01/2025-10-02,Anniversary,123456789012,123456789012,AmazonS3,2025-10-01T00:00:00Z,Usage,Requests,GetObject,SKU4,USD,9.00,0\n";
    let mut aws_days = Days::new();
    aws_days.include(date(2025, 10, 1));
    let mut gz = GzEncoder::new(Vec::new(), Compression::default());
    gz.write_all(aws_csv.as_bytes())?;
    let gz_bytes = gz.finish()?;
    let rows = parse_aws_cur_gzip(gz_bytes.as_slice(), &aws_scope, &mut aws_days)?;
    assert_eq!(rows, 5);
    let aws_total: Decimal = aws_days
        .lines_for(date(2025, 10, 1))
        .iter()
        .map(|l| l.amount)
        .sum();
    // 1.25 (deduplicated) + 3.50 (SavingsPlan effective cost); Tax and AmazonS3 skipped
    assert_eq!(aws_total.to_string(), "4.75");

    // Conflicting duplicate AWS line identity must error
    let conflict_csv = "\
identity/LineItemId,identity/TimeInterval,bill/BillType,bill/PayerAccountId,lineItem/UsageAccountId,lineItem/ProductCode,lineItem/UsageStartDate,lineItem/LineItemType,lineItem/UsageType,lineItem/Operation,product/sku,lineItem/CurrencyCode,lineItem/UnblendedCost\n\
id-1,t,Anniversary,123456789012,123456789012,AmazonBedrock,2025-10-01T00:00:00Z,Usage,U,O,S,USD,1.00\n\
id-1,t,Anniversary,123456789012,123456789012,AmazonBedrock,2025-10-01T00:00:00Z,Usage,U,O,S,USD,2.00\n";
    let mut d_conflict = Days::new();
    d_conflict.include(date(2025, 10, 1));
    assert!(parse_aws_cur_csv(conflict_csv.as_bytes(), &aws_scope, &mut d_conflict).is_err());
    Ok(())
}

#[test]
fn azure_and_google_parsers_and_manifests() -> TestResult {
    // Azure scope, manifest & BOM CSV
    let az_scope: AzureScope = parse_azure_scope(
        br#"{"billing_scope":"/subscriptions/11111111-1111-1111-1111-111111111111","export_name":"daily","storage_account":"acct123","container":"exports"}"#,
    )?;
    let az_manifest = br#"{
        "byteCount":100,"blobCount":1,"dataRowCount":2,
        "exportConfig":{"exportName":"daily","resourceId":"/subscriptions/11111111-1111-1111-1111-111111111111/providers/Microsoft.CostManagement/exports/daily","type":"AmortizedCost"},
        "deliveryConfig":{"fileFormat":"Csv","compressionMode":"Gzip"},
        "runInfo":{"submittedTime":"2025-10-02T00:00:00Z","runId":"r1","startDate":"2025-10-01","endDate":"2025-10-31"},
        "blobs":[{"blobName":"part.csv.gz","byteCount":100,"dataRowCount":2}]
    }"#;
    assert_eq!(parse_azure_manifest(az_manifest, &az_scope)?.blob_count, 1);

    let az_csv = "\u{feff}Date,SubscriptionId,MeterCategory,MeterSubCategory,MeterId,ChargeType,BillingCurrencyCode,CostInBillingCurrency\n\
2025-10-01,11111111-1111-1111-1111-111111111111,Cognitive Services,Azure Open AI,m1,Usage,USD,2.50\n\
2025-10-01,11111111-1111-1111-1111-111111111111,Cognitive Services,Azure Open AI,m1,Tax,USD,0.25\n";
    let mut az_days = Days::new();
    az_days.include(date(2025, 10, 1));
    let mut az_gz = GzEncoder::new(Vec::new(), Compression::default());
    az_gz.write_all(az_csv.as_bytes())?;
    let az_count = parse_azure_gzip(az_gz.finish()?.as_slice(), &az_scope, &mut az_days)?;
    assert_eq!(az_count, 2);
    assert_eq!(
        az_days
            .lines_for(date(2025, 10, 1))
            .iter()
            .map(|l| l.amount)
            .sum::<Decimal>()
            .to_string(),
        "2.50"
    );
    assert!(parse_azure_csv(b"".as_slice(), &az_scope, &mut az_days).is_err());

    // Google scope, watermark & rows
    let _gscope = parse_google_scope(
        br#"{"billing_account_id":"012345-6789AB-CDEF01","bigquery_project_id":"my-bq-project","dataset_id":"billing_ds","table_id":"gcp_billing_export"}"#,
    )?;
    let grows = vec![
        GoogleRow {
            day: "2025-10-01".to_owned(),
            service: GOOGLE_VERTEX_SERVICE_ID.to_owned(),
            sku: "SKU-GEMINI".to_owned(),
            currency: "USD".to_owned(),
            amount: "12.34".to_owned(),
            kind: "cost".to_owned(),
            revision: "2025-10-05T00:00:00Z".to_owned(),
        },
        GoogleRow {
            day: "2025-10-02".to_owned(),
            service: String::new(),
            sku: String::new(),
            currency: String::new(),
            amount: String::new(),
            kind: String::new(),
            revision: "2025-10-05T00:00:00Z".to_owned(),
        },
    ];
    let wm = parse_google_watermark(&grows)?;
    let gdays = parse_google_days(
        &grows,
        date(2025, 10, 1),
        date(2025, 11, 1),
        wm.date_naive(),
    )?;
    assert_eq!(gdays.dates().len(), 2);
    assert_eq!(
        gdays.lines_for(date(2025, 10, 1))[0].amount.to_string(),
        "12.34"
    );
    assert_eq!(gdays.lines_for(date(2025, 10, 2)).len(), 0);
    Ok(())
}

#[test]
fn billing_month_scheduling_line_item_truncation_and_reconciliation() -> TestResult {
    let long = "x".repeat(300);
    let truncated = line_item(&long);
    assert_eq!(truncated.len(), 256);
    assert_eq!(truncated, line_item(&long));

    let months = pending_months(date(2025, 10, 15), date(2025, 8, 1), &[]);
    assert_eq!(
        months,
        vec![date(2025, 10, 1), date(2025, 9, 1), date(2025, 8, 1)]
    );
    assert_eq!(
        month_order(
            &months,
            Some(Resume {
                period: date(2025, 9, 1),
                remaining: 2,
            }),
            0,
        ),
        vec![date(2025, 9, 1), date(2025, 8, 1)]
    );
    let (win_from, win_to) = polling_window(date(2025, 10, 15), Some(date(2025, 10, 12)));
    assert_eq!(win_from, date(2025, 10, 8));
    assert_eq!(win_to, date(2025, 10, 15));

    let resume = walk_months(&months, None, 0, 2, |m| {
        if m == date(2025, 8, 1) {
            Err(BillingError::budget())
        } else {
            Ok(())
        }
    })?;
    let r = resume.ok_or("expected resume cursor")?;
    assert_eq!(r.period, date(2025, 8, 1));
    assert_eq!(r.remaining, 1);

    let pid = Uuid::now_v7();
    let report = build_reconciliation_report(ReconcileInputs {
        window: ReconcileRange {
            start: date(2025, 10, 1),
            end: date(2025, 10, 3),
        },
        imports: vec![ProviderImport {
            provider_id: pid,
            last_success_at: Some(utc(2025, 10, 9, 0, 0)),
            last_error_code: None,
            active: true,
        }],
        coverage: vec![CoveredDay {
            provider_id: pid,
            day: date(2025, 10, 1),
            last_success_at: Some(utc(2025, 10, 9, 0, 0)),
        }],
        invoiced: vec![InvoicedDay {
            provider_id: pid,
            day: date(2025, 10, 1),
            amount: Decimal::new(100, 0),
            currencies: vec!["USD".to_owned()],
        }],
        spend: vec![DaySpend {
            provider_id: pid,
            day: date(2025, 10, 1),
            attributed: Decimal::new(90, 0),
            priced_attempts: 9,
            unpriced_attempts: 1,
            incomplete_attempts: 0,
            excluded_caller_attempts: 0,
        }],
        currency: "USD".to_owned(),
        today: utc(2025, 10, 10, 0, 0),
    });
    assert_eq!(report.items.len(), 1);
    let item = &report.items[0];
    assert!(!item.provisional);
    assert_eq!(item.attributed_cost, "90");
    assert_eq!(item.invoiced_cost.as_deref(), Some("100"));
    assert_eq!(item.capture_rate.as_deref(), Some("0.9"));
    assert_eq!(item.unpriced_share.as_deref(), Some("0.1"));
    assert_eq!(report.totals.len(), 1);
    assert_eq!(report.totals[0].capture_rate.as_deref(), Some("0.9"));
    Ok(())
}

#[test]
fn retention_bounds_and_cutoffs() -> TestResult {
    assert_eq!(validate_retention_days("retention.request_days", "30")?, 30);
    assert_eq!(validate_retention_days("retention.usage_days", "90")?, 90);
    assert_eq!(validate_retention_days("retention.audit_days", "365")?, 365);
    assert!(validate_retention_days("retention.request_days", "0").is_err());
    assert!(validate_retention_days("retention.request_days", "3651").is_err());

    let cutoffs = compute_cutoffs(utc(2026, 5, 10, 14, 37), 30, 90, 365);
    assert_eq!(cutoffs.request, utc(2026, 4, 10, 14, 37));
    assert_eq!(cutoffs.usage, utc(2026, 2, 9, 14, 37));
    assert_eq!(cutoffs.anchor_cutoff(), utc(2026, 2, 9, 14, 0));
    assert_eq!(cutoffs.audit, utc(2025, 5, 10, 14, 37));
    Ok(())
}

fn sample_routing_price(
    rev_id: &str,
    provider_id: Option<&str>,
    input: &str,
    rev: i32,
    eff: DateTime<Utc>,
) -> RoutingPrice {
    RoutingPrice::from_parts(
        Price {
            provider_kind: "openai".to_owned(),
            provider_id: provider_id.map(str::to_owned),
            model: "gpt-4o".to_owned(),
            operation: "generation".to_owned(),
            input_per_million: Some(input.to_owned()),
            currency: "USD".to_owned(),
            ..Price::default()
        },
        rev_id.to_owned(),
        rev,
        eff,
    )
}

fn fixture_signals_inputs(now: DateTime<Utc>) -> Result<Inputs, Box<dyn std::error::Error>> {
    let p_kind = sample_routing_price("rev-kind", None, "5", 1, utc(2025, 1, 1, 0, 0));
    let p_prov = sample_routing_price("rev-prov", Some("prov-1"), "3", 1, utc(2025, 1, 1, 0, 0));
    let p_future =
        sample_routing_price("rev-future", Some("prov-1"), "1", 2, utc(2027, 1, 1, 0, 0));
    let d_kind = RoutingDiscount::from_parts(
        "d-kind".to_owned(),
        "openai".to_owned(),
        None,
        None,
        "0.9".to_owned(),
        utc(2025, 1, 1, 0, 0),
        utc(2025, 1, 1, 0, 0),
    )?;
    let d_prov = RoutingDiscount::from_parts(
        "d-prov".to_owned(),
        "openai".to_owned(),
        None,
        Some("prov-1".to_owned()),
        "0.75".to_owned(),
        utc(2025, 1, 1, 0, 0),
        utc(2025, 1, 1, 0, 0),
    )?;
    let card_inst = RoutingRateCard {
        id: "card-inst".to_owned(),
        organization_id: None,
        project_id: None,
        revisions: vec![RoutingCardRevision::from_parts(
            "cr-inst".to_owned(),
            1,
            "1.1".to_owned(),
            utc(2025, 1, 1, 0, 0),
            Vec::new(),
        )?],
    };
    let card_org = RoutingRateCard {
        id: "card-org".to_owned(),
        organization_id: Some("org-1".to_owned()),
        project_id: None,
        revisions: vec![RoutingCardRevision::from_parts(
            "cr-org".to_owned(),
            1,
            "1.2".to_owned(),
            utc(2025, 1, 1, 0, 0),
            Vec::new(),
        )?],
    };
    let mut inputs = Inputs::default();
    inputs.refreshed_at = now;
    inputs.prices = vec![p_kind, p_prov, p_future];
    inputs.discounts = vec![d_kind, d_prov];
    inputs.rate_cards = vec![card_inst, card_org];
    inputs
        .project_organizations
        .insert("proj-1".to_owned(), "org-1".to_owned());
    inputs.performance.insert(
        "prov-1\0gpt-4o\0generation\0streaming".to_owned(),
        Performance {
            sample_count: 25,
            latency_ms: 123.4,
            throughput: Some(45.9),
            observed_at: now,
        },
    );
    inputs.build_indexes();
    Ok(inputs)
}

#[test]
fn signals_scope_precedence_and_staleness() -> TestResult {
    let now = utc(2026, 5, 10, 12, 0);
    let inputs = fixture_signals_inputs(now)?;

    let picked_price = inputs
        .price("openai", "prov-1", "", "gpt-4o", "generation", now)
        .ok_or("expected price")?;
    assert_eq!(picked_price.revision_id, "rev-prov");
    assert_eq!(picked_price.price.input_per_million.as_deref(), Some("3"));

    let picked_disc = inputs
        .discount("openai", "prov-1", "", now)
        .ok_or("expected discount")?;
    assert_eq!(picked_disc.id, "d-prov");

    let (picked_card, pinned) = inputs.rate_card_revision(Some("proj-1"), now);
    assert!(pinned);
    assert_eq!(picked_card.ok_or("expected org rate card")?.id, "cr-org");

    let perf = inputs
        .metrics("prov-1", "gpt-4o", "generation", "streaming", now)
        .ok_or("expected performance metrics")?;
    let perf_json = serde_json::to_string(perf)?;
    assert_eq!(
        perf_json,
        r#"{"latency_ms":124,"samples":25,"output_tokens_per_second":45,"observed_at":"2026-05-10T12:00:00Z"}"#
    );

    // Stale inputs (>60s old) return None for all lookups
    let later = utc(2026, 5, 10, 12, 2);
    assert!(
        inputs
            .price("openai", "prov-1", "", "gpt-4o", "generation", later)
            .is_none()
    );
    assert!(inputs.discount("openai", "prov-1", "", later).is_none());
    assert!(inputs.rate_card_revision(Some("proj-1"), later).0.is_none());
    assert!(
        inputs
            .metrics("prov-1", "gpt-4o", "generation", "streaming", later)
            .is_none()
    );
    Ok(())
}
