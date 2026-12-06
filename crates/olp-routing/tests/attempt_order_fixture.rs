use std::error::Error;
use std::fs;
use std::path::PathBuf;

use olp_routing::{Options, RouteFidelity, Snapshot, select};
use serde::Deserialize;

type TestResult = Result<(), Box<dyn Error>>;
type SeedExpectation<'a> = (&'a [u8], &'a [(&'a str, f64)]);

#[derive(Deserialize)]
struct FixtureCorpus {
    snapshot: Snapshot,
}

fn load_fixture_snapshot() -> Result<Snapshot, Box<dyn Error>> {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../tests/fixtures/routing/attempt-order.json");
    let raw = fs::read(&path)?;
    let corpus: FixtureCorpus = serde_json::from_slice(&raw)?;
    Ok(corpus.snapshot)
}

#[test]
fn attempt_order_fixture_compiles_and_requires_explicit_profiles() -> TestResult {
    let snapshot = load_fixture_snapshot()?;
    assert!(!snapshot.routes.is_empty());
    let view = snapshot.compiled_view()?;
    assert_eq!(view.generation().ordinal, 42);
    assert_eq!(view.route_count(), 1);
    assert_eq!(view.provider_count(), 4);

    for slug in view.route_slugs() {
        let mut candidate = snapshot.clone();
        for provider in candidate.providers.values_mut() {
            provider.identity.profile_id.clear();
            provider.identity.profile_revision.clear();
        }
        if let Some(route) = candidate.routes.get_mut(&slug) {
            route.fidelity = RouteFidelity::strict();
        }
        assert!(
            candidate.compile().is_err(),
            "strict route {slug} must refuse compilation without explicit profiles"
        );
    }
    Ok(())
}

#[test]
fn attempt_order_fixture_exact_candidate_order_and_scores() -> TestResult {
    let view = load_fixture_snapshot()?.compiled_view()?;

    let expected: &[SeedExpectation<'_>] = &[
        (
            b"seed-1",
            &[
                ("018f0000-0000-7000-8000-000000000102", 4.241_071),
                ("018f0000-0000-7000-8000-000000000101", 0.758_740),
                ("018f0000-0000-7000-8000-000000000103", 131.896_028),
            ],
        ),
        (
            b"seed-2",
            &[
                ("018f0000-0000-7000-8000-000000000102", 1.068_497),
                ("018f0000-0000-7000-8000-000000000101", 0.718_655),
                ("018f0000-0000-7000-8000-000000000103", 147.963_186),
            ],
        ),
        (
            b"seed-3",
            &[
                ("018f0000-0000-7000-8000-000000000101", 21.396_528),
                ("018f0000-0000-7000-8000-000000000102", 4.938_638),
                ("018f0000-0000-7000-8000-000000000103", 83.709_183),
            ],
        ),
        (
            b"seed-4",
            &[
                ("018f0000-0000-7000-8000-000000000102", 14.980_530),
                ("018f0000-0000-7000-8000-000000000101", 3.336_757),
                ("018f0000-0000-7000-8000-000000000103", 193.667_060),
            ],
        ),
        (
            b"alpha-seed",
            &[
                ("018f0000-0000-7000-8000-000000000102", 21.035_176),
                ("018f0000-0000-7000-8000-000000000101", 0.393_032),
                ("018f0000-0000-7000-8000-000000000103", 498.014_404),
            ],
        ),
    ];

    for (seed, want) in expected {
        let plan = select(
            &view,
            "team-chat",
            "generation",
            "openai",
            "unary",
            seed,
            &Options::default(),
        )?;

        assert_eq!(plan.attempts.len(), want.len());
        for (attempt, (want_provider, want_score)) in plan.attempts.iter().zip(*want) {
            assert_eq!(attempt.provider_id, *want_provider);
            assert!(
                (attempt.score - want_score).abs() < 1e-5,
                "seed {:?} provider {}: got score {}, want {}",
                String::from_utf8_lossy(seed),
                attempt.provider_id,
                attempt.score,
                want_score
            );
        }

        let disabled = plan
            .decisions
            .iter()
            .find(|d| d.provider_id == "018f0000-0000-7000-8000-000000000104")
            .ok_or("disabled provider missing from decisions")?;
        assert!(!disabled.eligible);
        assert_eq!(disabled.reason.as_deref(), Some("provider_not_active"));
    }
    Ok(())
}

#[test]
fn attempt_order_fixture_streaming_filters_uncertified_fallback_and_respects_weights() -> TestResult
{
    let view = load_fixture_snapshot()?.compiled_view()?;

    let stream_plan = select(
        &view,
        "team-chat",
        "generation",
        "openai",
        "streaming",
        b"seed-1",
        &Options::default(),
    )?;
    assert_eq!(stream_plan.attempts.len(), 2);
    assert!(
        stream_plan
            .attempts
            .iter()
            .all(|a| a.provider_id != "018f0000-0000-7000-8000-000000000103")
    );
    let fallback_decision = stream_plan
        .decisions
        .iter()
        .find(|d| d.provider_id == "018f0000-0000-7000-8000-000000000103")
        .ok_or("fallback decision missing")?;
    assert!(!fallback_decision.eligible);
    assert_eq!(
        fallback_decision.reason.as_deref(),
        Some("capability_not_certified")
    );

    let mut beta_wins = 0_usize;
    for idx in 0..1000_u32 {
        let seed = format!("distribution-{idx}");
        let plan = select(
            &view,
            "team-chat",
            "generation",
            "openai",
            "unary",
            seed.as_bytes(),
            &Options::default(),
        )?;
        if plan.attempts[0].provider_id == "018f0000-0000-7000-8000-000000000102" {
            beta_wins += 1;
        }
        assert_eq!(
            plan.attempts[2].provider_id, "018f0000-0000-7000-8000-000000000103",
            "priority 10 fallback must always trail priority 0 targets"
        );
    }
    assert!(
        (740..=860).contains(&beta_wins),
        "weight 4 vs 1 expected ~800 wins for beta, got {beta_wins}"
    );
    Ok(())
}
