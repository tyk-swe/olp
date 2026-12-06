use std::collections::BTreeMap;
use std::path::PathBuf;

use chrono::{DateTime, TimeZone, Utc};
use olp_usage::event::{AttemptUsage, UsageEvidence, UsageQuantities};
use olp_usage::pricebook::lines::{charge_lines_kept, cost_lines_kept, sum_price_lines};
use olp_usage::pricebook::normalize::{Normalizer, validate_prices};
use olp_usage::pricebook::select::{PricingInputs, evaluate_pricing_inputs};
use olp_usage::rates::{
    Cost, Price, PriceTier, PriceWindowPeriod, PriceWindows, RoutingCardRevision, RoutingDiscount,
    RoutingPrice, apply_markup, decode_price_row_json, evaluate_price, scale_price_lines,
};
use serde::Deserialize;

type TestResult = Result<(), Box<dyn std::error::Error>>;

fn utc(y: i32, m: u32, d: u32, h: u32, min: u32) -> DateTime<Utc> {
    Utc.with_ymd_and_hms(y, m, d, h, min, 0)
        .single()
        .unwrap_or_else(Utc::now)
}

fn usage_tokens(input: i64, output: i64) -> AttemptUsage {
    AttemptUsage {
        quantities: UsageQuantities {
            input_tokens: Some(input),
            output_tokens: Some(output),
            ..UsageQuantities::default()
        },
        evidence: UsageEvidence::ObservedComplete,
        deferred: false,
    }
}

#[test]
fn exact_cost_max_clamping_and_markup() -> TestResult {
    let max = Cost::max_cost();
    assert_eq!(max.to_string(), "999999999999.999999999999");

    let marked = apply_markup(&max, "1.5").ok_or("apply_markup failed")?;
    assert_eq!(marked.to_string(), "1499999999999.999999999999");
    assert_eq!(
        marked.for_storage().to_string(),
        "999999999999.999999999999"
    );

    assert_eq!(
        Cost::parse("0.010000").ok_or("parse 0.01")?.to_string(),
        "0.01"
    );
    assert_eq!(Cost::parse("0").ok_or("parse 0")?.to_string(), "0");
    assert!(Cost::parse("-1").is_none());
    Ok(())
}

#[test]
fn token_modalities_cache_fallbacks_tiers_windows_and_batch() -> TestResult {
    let price = Price {
        provider_kind: "openai".to_owned(),
        model: "gpt-4o".to_owned(),
        operation: "generation".to_owned(),
        currency: "USD".to_owned(),
        input_per_million: Some("2.00".to_owned()),
        cached_input_per_million: Some("1.00".to_owned()),
        cache_write_input_per_million: Some("2.50".to_owned()),
        cache_write_5m_input_per_million: Some("3.00".to_owned()),
        output_per_million: Some("8.00".to_owned()),
        audio_input_per_million: Some("40.00".to_owned()),
        audio_output_per_million: Some("80.00".to_owned()),
        per_request: Some("0.005".to_owned()),
        batch_multiplier: Some("0.5".to_owned()),
        tool_calls: BTreeMap::from([("web_search".to_owned(), "0.025".to_owned())]),
        tiers: vec![PriceTier {
            above_input_tokens: 200_000,
            input_per_million: Some("4.00".to_owned()),
            output_per_million: Some("16.00".to_owned()),
            ..PriceTier::default()
        }],
        windows: Some(PriceWindows {
            time_zone: "America/New_York".to_owned(),
            periods: vec![PriceWindowPeriod {
                days: vec![1, 2, 3, 4, 5],
                start: "09:00".to_owned(),
                end: "17:00".to_owned(),
                multiplier: "1.25".to_owned(),
            }],
        }),
        ..Price::default()
    };

    let usage = AttemptUsage {
        quantities: UsageQuantities {
            input_tokens: Some(1_000_000),
            output_tokens: Some(500_000),
            cached_input_tokens: Some(200_000),
            cache_write_input_tokens: Some(100_000),
            cache_write_5m_input_tokens: Some(60_000),
            cache_write_1h_input_tokens: Some(40_000),
            audio_input_tokens: Some(100_000),
            cached_audio_input_tokens: Some(50_000),
            audio_output_tokens: Some(100_000),
            tool_calls: BTreeMap::from([("web_search".to_owned(), 2)]),
            batch: true,
            ..UsageQuantities::default()
        },
        evidence: UsageEvidence::ObservedComplete,
        deferred: false,
    };

    // 2026-07-06 is Monday in EDT (UTC-4); 14:00 UTC = 10:00 EDT (inside 09:00-17:00 window, 1.25x)
    // Input > 200_000 activates tier (>200000): input=4.00, output=16.00; fallback chain uses tier input=4.00
    let evaluated = evaluate_price(
        Some(&price),
        &usage,
        utc(2026, 7, 6, 14, 0),
        true,
        Some("0.8"),
    );
    assert!(evaluated.complete);
    // All input tokens billed at tier input=4.00 => 1M * 4.00 = 4.00
    // All output tokens billed at tier output=16.00 => 0.5M * 16.00 = 8.00
    // per_request=0.005, tool_calls: 2 * 0.025 = 0.05 => base = 12.055
    // window 1.25x * batch 0.5x = 0.625 => list_cost = 12.055 * 0.625 = 7.534375
    // discount 0.8x => cost = 7.534375 * 0.8 = 6.0275
    assert_eq!(evaluated.list_cost.to_string(), "7.534375");
    assert_eq!(evaluated.cost.to_string(), "6.0275");
    assert!(evaluated.components.contains(&"tiers".to_owned()));
    assert!(evaluated.components.contains(&"windows".to_owned()));
    assert!(
        evaluated
            .components
            .contains(&"batch_multiplier".to_owned())
    );
    assert!(evaluated.components.contains(&"discount".to_owned()));

    // Verify SKU price lines reconstruct the exact list and contracted totals
    let lines_json = serde_json::to_vec(&evaluated.lines)?;
    let (sum_list, sum_contracted) = sum_price_lines(&lines_json)?;
    assert_eq!(sum_list.to_string(), "7.534375");
    assert_eq!(sum_contracted.to_string(), "6.0275");

    // Outside window: 2026-07-06 04:00 UTC = 00:00 EDT (outside 09:00-17:00), base tier (100k <= 200k)
    let off_peak = evaluate_price(
        Some(&price),
        &usage_tokens(100_000, 50_000),
        utc(2026, 7, 6, 4, 0),
        true,
        None,
    );
    assert!(off_peak.complete);
    // 0.1M * 2.00 + 0.05M * 8.00 + 0.005 = 0.2 + 0.4 + 0.005 = 0.605
    assert_eq!(off_peak.cost.to_string(), "0.605");
    Ok(())
}

#[test]
fn retained_exact_rational_single_rounding_matches_go() {
    let price = Price {
        provider_kind: "openai".to_owned(),
        model: "gpt-4o".to_owned(),
        operation: "fine_tuning".to_owned(),
        currency: "USD".to_owned(),
        training_per_million: Some("0.00000049".to_owned()),
        cache_storage_per_million_token_hour: Some("0.001764".to_owned()),
        container_per_session: BTreeMap::from([("4g".to_owned(), "0.03".to_owned())]),
        ..Price::default()
    };
    let usage = AttemptUsage {
        quantities: UsageQuantities {
            training_tokens: Some(1),
            cache_token_seconds: Some("1".to_owned()),
            ..UsageQuantities::default()
        },
        evidence: UsageEvidence::ObservedComplete,
        deferred: false,
    };
    // Each term is 0.49e-12 individually (would round to 0 separately),
    // but exact rational sum is 0.98e-12 -> rounds once to 1e-12 ("0.000000000001")!
    let evaluated = evaluate_price(Some(&price), &usage, utc(2026, 1, 1, 0, 0), true, None);
    assert!(evaluated.complete);
    assert_eq!(evaluated.cost.to_string(), "0.000000000001");

    let with_container = AttemptUsage {
        quantities: UsageQuantities {
            container_sessions: BTreeMap::from([("4g".to_owned(), 3)]),
            ..UsageQuantities::default()
        },
        evidence: UsageEvidence::ObservedComplete,
        deferred: false,
    };
    let cont_eval = evaluate_price(
        Some(&price),
        &with_container,
        utc(2026, 1, 1, 0, 0),
        true,
        None,
    );
    assert!(cont_eval.complete);
    assert_eq!(cont_eval.cost.to_string(), "0.09");
}

#[test]
fn routing_price_bounds_floor_and_rate_card_charge() -> TestResult {
    let base = Price {
        provider_kind: "openai".to_owned(),
        model: "gpt-4o".to_owned(),
        operation: "generation".to_owned(),
        currency: "USD".to_owned(),
        input_per_million: Some("5.00".to_owned()),
        output_per_million: Some("15.00".to_owned()),
        per_request: Some("0.01".to_owned()),
        tiers: vec![PriceTier {
            above_input_tokens: 100_000,
            input_per_million: Some("10.00".to_owned()),
            output_per_million: Some("30.00".to_owned()),
            ..PriceTier::default()
        }],
        ..Price::default()
    };
    let rp = RoutingPrice::from_parts(base, "rev-1".to_owned(), 1, utc(2025, 1, 1, 0, 0));
    let discount = RoutingDiscount::from_parts(
        "disc-1".to_owned(),
        "openai".to_owned(),
        None,
        None,
        "0.9".to_owned(),
        utc(2025, 1, 1, 0, 0),
        utc(2025, 1, 1, 0, 0),
    )?;
    let bound = rp
        .cost_bound(
            150_000,
            10_000,
            true,
            utc(2026, 1, 1, 0, 0),
            Some(&discount),
        )
        .ok_or("cost_bound returned None")?;
    // Above tier: (0.15 * 10 + 0.01 * 30 + 0.01) * 0.9 = 1.81 * 0.9 = 1.629
    assert_eq!(bound.to_string(), "1.629");

    let floor = rp
        .cost_floor(50_000, utc(2026, 1, 1, 0, 0), Some(&discount))
        .ok_or("cost_floor returned None")?;
    // Base tier: (0.05 * 5 + 0.01) * 0.9 = 0.26 * 0.9 = 0.234
    assert_eq!(floor.to_string(), "0.234");

    let wf_bound = rp
        .workflow_model_cost_bound(150_000, 10_000, Some(&discount))
        .ok_or("workflow_model_cost_bound returned None")?;
    assert_eq!(wf_bound.to_string(), "1.629");

    let card = RoutingCardRevision::from_parts(
        "card-1".to_owned(),
        3,
        "1.5".to_owned(),
        utc(2025, 1, 1, 0, 0),
        Vec::new(),
    )?;
    let cost = rp
        .cost(
            &usage_tokens(100_000, 10_000),
            utc(2026, 1, 1, 0, 0),
            true,
            None,
        )
        .ok_or("cost returned None")?;
    // At threshold (100_000 is not > 100_000): 0.1 * 5 + 0.01 * 15 + 0.01 = 0.66
    assert_eq!(cost.to_string(), "0.66");
    let charge = card
        .charge(
            &usage_tokens(100_000, 10_000),
            utc(2026, 1, 1, 0, 0),
            true,
            Some(&cost),
            "openai",
            "",
            "gpt-4o",
            "generation",
        )
        .ok_or("charge returned None")?;
    assert_eq!(charge.to_string(), "0.99");
    Ok(())
}

#[derive(Deserialize)]
struct GoldenMoneyFile {
    #[serde(rename = "vector store")]
    vector_store: Vec<GoldenStep>,
    video: Vec<GoldenStep>,
}

#[derive(Deserialize)]
struct GoldenStep {
    step: String,
    operation: String,
    cost: Option<String>,
    attempts: Vec<GoldenAttempt>,
    holds: Vec<GoldenHold>,
}

#[derive(Deserialize)]
struct GoldenAttempt {
    committed: bool,
    price: Option<GoldenPrice>,
}

#[derive(Deserialize)]
struct GoldenPrice {
    cost: Option<String>,
    card_revision: i32,
    card_markup: String,
}

#[derive(Deserialize)]
struct GoldenHold {
    basis: String,
    settled: Vec<String>,
}

fn golden_price(operation: &str, effective: DateTime<Utc>) -> RoutingPrice {
    RoutingPrice::from_parts(
        Price {
            provider_kind: "openai".to_owned(),
            model: "golden".to_owned(),
            operation: operation.to_owned(),
            input_per_million: Some("2000".to_owned()),
            output_per_million: Some("8000".to_owned()),
            unit_price: Some("0.04".to_owned()),
            per_request: Some("0.01".to_owned()),
            storage_per_gib_day: Some("0.10".to_owned()),
            currency: "USD".to_owned(),
            ..Price::default()
        },
        "0198a8c0-0000-7000-8000-0000000041ce".to_owned(),
        1,
        effective,
    )
}

#[test]
fn golden_money_fixture_exact_parity() -> TestResult {
    let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
    let golden_path = manifest_dir.join("../../tests/integration/testdata/money.golden.json");
    let raw = std::fs::read(&golden_path)?;
    let golden: GoldenMoneyFile = serde_json::from_slice(&raw)?;

    let effective = utc(2024, 1, 1, 0, 0);
    let card = RoutingCardRevision::from_parts(
        "0198a8c0-0000-7000-8000-00000000ca4d".to_owned(),
        3,
        "1.5".to_owned(),
        effective,
        Vec::new(),
    )?;

    for step in golden.vector_store.iter().chain(golden.video.iter()) {
        for attempt in &step.attempts {
            let Some(ref expected_price) = attempt.price else {
                continue;
            };
            assert_eq!(expected_price.card_revision, card.revision);
            assert_eq!(expected_price.card_markup, card.markup);

            let rp = golden_price(&step.operation, effective);
            let usage = if step.operation == "video_create" {
                AttemptUsage {
                    quantities: UsageQuantities {
                        media_units: Some("4".to_owned()),
                        ..UsageQuantities::default()
                    },
                    evidence: if attempt.committed {
                        UsageEvidence::ObservedComplete
                    } else {
                        UsageEvidence::UnobservedComplete
                    },
                    deferred: false,
                }
            } else {
                AttemptUsage {
                    quantities: UsageQuantities::default(),
                    evidence: if attempt.committed {
                        UsageEvidence::ObservedComplete
                    } else {
                        UsageEvidence::UnobservedComplete
                    },
                    deferred: false,
                }
            };

            let computed_cost = if usage.evidence.observed() {
                rp.cost(&usage, utc(2026, 1, 1, 0, 0), attempt.committed, None)
                    .map(|c| c.to_string())
            } else {
                None
            };
            assert_eq!(
                computed_cost, expected_price.cost,
                "golden mismatch on step '{}' ({})",
                step.step, step.operation
            );
            if let Some(ref step_cost) = step.cost {
                assert_eq!(computed_cost.as_deref(), Some(step_cost.as_str()));
            }
            if let Some(cost_str) = computed_cost {
                let parsed = Cost::parse(&cost_str).ok_or("parse computed cost")?;
                let charge = card
                    .charge(
                        &usage,
                        utc(2026, 1, 1, 0, 0),
                        attempt.committed,
                        Some(&parsed),
                        "openai",
                        "",
                        "golden",
                        &step.operation,
                    )
                    .ok_or("card charge")?;
                for hold in &step.holds {
                    for settled in &hold.settled {
                        if hold.basis == "charge" {
                            assert_eq!(charge.to_string(), *settled);
                        } else {
                            assert_eq!(cost_str, *settled);
                        }
                    }
                }
            }
        }
    }
    Ok(())
}

#[test]
fn pricebook_evaluation_lines_guard_and_normalization() -> TestResult {
    let row_json = br#"{
        "provider_kind":"openai",
        "model":"gpt-4o",
        "operation":"generation",
        "input_per_million":"2.5",
        "output_per_million":"10",
        "currency":"USD"
    }"#;
    let decoded = decode_price_row_json(row_json)?;
    assert_eq!(decoded.model, "gpt-4o");

    let inputs = PricingInputs {
        pricing_revision_id: Some("rev-1".to_owned()),
        currency: Some("USD ".to_owned()),
        price_doc: Some(row_json.to_vec()),
        discount_id: Some("disc-1".to_owned()),
        discount_multiplier: Some("0.8".to_owned()),
        rate_card_revision_id: Some("card-rev-1".to_owned()),
        rate_card_markup: Some("1.25".to_owned()),
        ..PricingInputs::default()
    };
    let pricing = evaluate_pricing_inputs(
        &inputs,
        &usage_tokens(1_000_000, 500_000),
        utc(2026, 1, 1, 0, 0),
        true,
        true,
    )?;
    // list = 2.5 + 5.0 = 7.5; contracted = 7.5 * 0.8 = 6.0; charge = 6.0 * 1.25 = 7.5
    assert!(pricing.complete);
    assert_eq!(pricing.currency.as_deref(), Some("USD"));
    assert_eq!(pricing.list_cost.as_deref(), Some("7.5"));
    assert_eq!(pricing.contracted_cost.as_deref(), Some("6"));
    assert_eq!(pricing.estimated_cost.as_deref(), Some("6"));
    assert_eq!(pricing.charge.as_deref(), Some("7.5"));
    assert!(pricing.cost_lines.is_some());
    assert!(pricing.charge_lines.is_some());

    // Tampered totals drop cost/charge lines cleanly
    assert!(cost_lines_kept(pricing.cost_lines.as_deref(), Some("999"), Some("6")).is_none());
    assert!(charge_lines_kept(pricing.charge_lines.as_deref(), Some("999")).is_none());

    // Scale price lines round-trip
    let raw_lines: Vec<olp_usage::rates::PriceLine> =
        serde_json::from_slice(pricing.cost_lines.as_deref().ok_or("missing cost_lines")?)?;
    let scaled = scale_price_lines(&raw_lines, "1.25")?;
    let scaled_json = serde_json::to_vec(&scaled)?;
    let (_, scaled_total) = sum_price_lines(&scaled_json)?;
    assert_eq!(scaled_total.to_string(), "7.5");

    // Validation catches mixed currencies and duplicate scoped dimensions
    let norm = Normalizer::default();
    let p1 = Price {
        provider_kind: "openai".to_owned(),
        model: "gpt-4o".to_owned(),
        operation: "generation".to_owned(),
        input_per_million: Some("2.5".to_owned()),
        currency: "usd".to_owned(),
        ..Price::default()
    };
    let mut p2 = p1.clone();
    p2.currency = "eur".to_owned();
    assert!(validate_prices(&[p1.clone(), p2], norm).is_err());
    assert!(validate_prices(&[p1.clone(), p1.clone()], norm).is_err());
    let (cleaned, currency) = validate_prices(&[p1], norm)?;
    assert_eq!(currency, "USD");
    assert_eq!(cleaned[0].currency, "USD");
    Ok(())
}
