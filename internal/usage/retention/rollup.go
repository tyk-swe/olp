package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

// Deleting and aggregating the same rows in one statement keeps a late stream
// event out of the delete set until a later pass, and makes repeated rollups
// additive for an hour that already carries retained totals.
const rollupSQL = `WITH candidates AS (
      SELECT ctid FROM olp.attempt_usage_facts
       WHERE observed_at < date_trunc('hour', $1::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
       LIMIT $2 FOR UPDATE SKIP LOCKED
    ), expired AS (
      DELETE FROM olp.attempt_usage_facts fact USING candidates
       WHERE fact.ctid = candidates.ctid
      RETURNING request_id, usage_complete, route_slug, provider_id, upstream_model, operation, surface, api_key_id,
                budget_group_id, observed_at, input_tokens, output_tokens, cached_input_tokens,
                cache_write_input_tokens, cache_write_5m_input_tokens, cache_write_1h_input_tokens,
                audio_input_tokens, cached_audio_input_tokens, audio_output_tokens,
                image_input_tokens, cached_image_input_tokens, image_output_tokens,
                media_units,
                estimated_cost, currency, charge_status, unpriced, unpriced_cause,
                request_counted, provider_request_counted, model_request_counted,
                target_request_counted, request_unpriced_counted, provider_unpriced_counted,
                model_unpriced_counted, target_unpriced_counted, request_incomplete_counted,
                provider_incomplete_counted, model_incomplete_counted, target_incomplete_counted,
                attribution, end_user_digest, budget_exempt, caller_credential, agent_principal_id, delegation_pair_digest, usage_observed, estimated_input_tokens, estimate_provenance, model_family,
                commitment_weight, commitment_amount, commitment_period, charge,
                list_cost, contracted_cost, cache_budget_cost, cache_budget_charge, response_cache,training_tokens,storage_byte_seconds,cache_token_seconds,container_sessions,
                charge_status <> 'not_billable' AND (NOT usage_complete OR unpriced OR NOT EXISTS(
                 SELECT 1 FROM olp.commitment_usage u WHERE u.attempt_id=fact.attempt_id)) AS focus_cost_detail_missing,
                charge_status <> 'not_billable' AS focus_charge_detail_missing
    ), bucketed AS (
      -- Keep the UTC reporting hour. Split its accounting rows at the latest
      -- applicable boundary, never at a reset that happened after the fact.
      SELECT e.*, GREATEST(olp.budget_bucket(e.observed_at), (
        SELECT max(CASE WHEN cfg->>'total_cost_limit' IS NULL THEN reset_at ELSE
          (SELECT start_at FROM olp.custom_budget_window(COALESCE(GREATEST(reset_at,anchor_at),created_at),
            olp.parse_budget_duration_secs(cfg->>'budget_duration'),e.observed_at))
          END)
        FROM (
          SELECT reset_at, anchor_at, created_at, cfg FROM (VALUES
            (k.spend_reset_at,NULL::timestamptz,k.created_at,k.effective_limits),
            (agent.spend_reset_at,NULL::timestamptz,agent.created_at,agent.effective_limits),
            (COALESCE(r.spend_reset_at,k.spend_reset_at),r.total_anchor_at,r.created_at,k.policy->'route_limits'->r.route_slug),
            (COALESCE(m.spend_reset_at,k.spend_reset_at),m.total_anchor_at,m.created_at,k.policy->'model_limits'->m.upstream_model),
            (bg.spend_reset_at,bg.total_anchor_at,bg.created_at,bg.effective_limits),
            (inst_acc.spend_reset_at,inst_acc.total_anchor_at,inst_acc.created_at,inst.budget_policy),
            (org_acc.spend_reset_at,org_acc.total_anchor_at,org_acc.created_at,org.budget_policy),
            (proj_acc.spend_reset_at,proj_acc.total_anchor_at,proj_acc.created_at,proj.budget_policy),
            (eu_key.spend_reset_at,eu_key.total_anchor_at,eu_key.created_at,
              CASE WHEN eu_key.id IS NULL THEN NULL ELSE olp.effective_limits(
                COALESCE(k.policy->'end_user_policy'->'overrides'->e.end_user_digest,k.policy->'end_user_policy'->'defaults'),
                proj.limit_templates->(k.policy->'end_user_policy'->>'limit_template')) END),
            (eu_proj.spend_reset_at,eu_proj.total_anchor_at,eu_proj.created_at,
              CASE WHEN eu_proj.id IS NULL THEN NULL ELSE olp.end_user_limits(
                proj.end_user_policy,e.end_user_digest,proj.limit_templates,eu.limit_template,eu.limits) END)
          ) AS fixed(reset_at,anchor_at,created_at,cfg)
          UNION ALL
          SELECT attr_acc.spend_reset_at,attr_acc.total_anchor_at,attr_acc.created_at,
                 proj.attribution_budgets->attr_acc.attribution_key->attr_acc.attribution_value
          FROM olp.aggregate_budget_accounts attr_acc
          WHERE proj.id IS NOT NULL AND attr_acc.project_id=proj.id AND attr_acc.attribution_key IS NOT NULL
            AND ((COALESCE(e.attribution,'{}'::jsonb) - 'delegation_pair') || CASE WHEN NULLIF(e.delegation_pair_digest,'') IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('delegation_pair',e.delegation_pair_digest) END)->>attr_acc.attribution_key=attr_acc.attribution_value
        ) AS owners
        WHERE COALESCE(GREATEST(reset_at,anchor_at),created_at) <= e.observed_at
      )) AS budget_bucket
      FROM expired e
      LEFT JOIN olp.api_keys_with_limits k ON k.id=e.api_key_id AND NOT e.budget_exempt
      LEFT JOIN olp.api_keys_with_limits agent ON agent.id=e.agent_principal_id AND NOT e.budget_exempt
      LEFT JOIN olp.aggregate_budget_accounts r ON r.api_key_id=k.id AND r.route_slug=e.route_slug
      LEFT JOIN olp.aggregate_budget_accounts m ON m.api_key_id=k.id AND m.upstream_model=e.upstream_model
      LEFT JOIN olp.budget_groups_with_limits bg ON bg.id=e.budget_group_id AND NOT e.budget_exempt
      LEFT JOIN olp.providers prov ON prov.id=e.provider_id AND NOT e.budget_exempt
      LEFT JOIN olp.routes rt ON rt.slug=e.route_slug AND NOT e.budget_exempt
      LEFT JOIN olp.projects proj ON proj.id=COALESCE(k.project_id,prov.project_id,rt.project_id) AND NOT e.budget_exempt
      LEFT JOIN olp.organizations org ON org.id=proj.organization_id
      LEFT JOIN olp.installation inst ON inst.singleton AND NOT e.budget_exempt
      LEFT JOIN olp.aggregate_budget_accounts inst_acc ON inst_acc.installation_id=inst.id
      LEFT JOIN olp.aggregate_budget_accounts org_acc ON org_acc.organization_id=org.id
      LEFT JOIN olp.aggregate_budget_accounts proj_acc ON proj_acc.project_id=proj.id AND proj_acc.attribution_key IS NULL
      LEFT JOIN olp.end_user_accounts eu_key ON eu_key.api_key_id=k.id AND eu_key.end_user_digest=e.end_user_digest AND NOT e.budget_exempt
      LEFT JOIN olp.project_end_users eu ON eu.project_id=proj.id AND eu.end_user_digest=e.end_user_digest AND NOT e.budget_exempt
      LEFT JOIN olp.end_user_accounts eu_proj ON eu_proj.project_id=proj.id AND eu_proj.end_user_digest=e.end_user_digest AND NOT e.budget_exempt
    ), rolled AS (
      INSERT INTO olp.attempt_usage_hourly
        (bucket, budget_bucket, route_slug, provider_id, upstream_model, operation, surface, api_key_id,
         budget_group_id, attribution, end_user_digest, budget_exempt, agent_principal_id, delegation_pair_digest,
         request_count, provider_request_count, model_request_count, target_request_count,
         input_tokens, output_tokens, cached_input_tokens,
         cache_write_input_tokens, cache_write_5m_input_tokens, cache_write_1h_input_tokens,
         audio_input_tokens, cached_audio_input_tokens, audio_output_tokens,
         image_input_tokens, cached_image_input_tokens, image_output_tokens,
         media_units, estimated_cost,
         request_unpriced_count, provider_unpriced_count, model_unpriced_count,
         target_unpriced_count, unpriced_attempt_count, request_incomplete_count,
         provider_incomplete_count, model_incomplete_count, target_incomplete_count, currency,
         model_family, estimate_provenance, estimated_input_tokens,
         estimate_reported_input_tokens, estimate_attempt_count,
         commitment_weight, commitment_amount, commitment_period, charge, uncharged_attempt_count,
         list_cost, contracted_cost, cache_budget_cost, cache_budget_charge, provider_cache_hit_count,training_tokens,storage_byte_seconds,cache_token_seconds,container_sessions,focus_cost_detail_missing,focus_charge_detail_missing,
         no_applicable_price_count, missing_price_component_count, incomplete_usage_unpriced_count,
         caller_credential, reconcil_caller_attempts)
      SELECT date_trunc('hour', observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',budget_bucket,
             route_slug, provider_id, upstream_model, operation, surface, api_key_id,
             budget_group_id, attribution, end_user_digest, budget_exempt, agent_principal_id, COALESCE(delegation_pair_digest,''),
             COUNT(*) FILTER (WHERE request_counted),
             COUNT(*) FILTER (WHERE provider_request_counted),
             COUNT(*) FILTER (WHERE model_request_counted),
             COUNT(*) FILTER (WHERE target_request_counted),
             COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
             COALESCE(SUM(cached_input_tokens), 0),
             COALESCE(SUM(cache_write_input_tokens), 0),
             COALESCE(SUM(cache_write_5m_input_tokens), 0),
             COALESCE(SUM(cache_write_1h_input_tokens), 0),
             COALESCE(SUM(audio_input_tokens), 0),
             COALESCE(SUM(cached_audio_input_tokens), 0),
             COALESCE(SUM(audio_output_tokens), 0),
             COALESCE(SUM(image_input_tokens), 0),
             COALESCE(SUM(cached_image_input_tokens), 0),
             COALESCE(SUM(image_output_tokens), 0),
             COALESCE(SUM(media_units), 0),
             SUM(estimated_cost),
             COUNT(*) FILTER (WHERE request_unpriced_counted),
             COUNT(*) FILTER (WHERE provider_unpriced_counted),
             COUNT(*) FILTER (WHERE model_unpriced_counted),
             COUNT(*) FILTER (WHERE target_unpriced_counted),
             COUNT(*) FILTER (WHERE charge_status <> 'not_billable' AND unpriced),
             COUNT(*) FILTER (WHERE request_incomplete_counted),
             COUNT(*) FILTER (WHERE provider_incomplete_counted),
             COUNT(*) FILTER (WHERE model_incomplete_counted),
             COUNT(*) FILTER (WHERE target_incomplete_counted), MAX(currency),
             model_family, estimate_provenance,
             COALESCE(SUM(estimated_input_tokens) FILTER (WHERE ` + reports.EstimatePaired + `), 0),
             COALESCE(SUM(input_tokens) FILTER (WHERE ` + reports.EstimatePaired + `), 0),
             COUNT(*) FILTER (WHERE ` + reports.EstimatePaired + `),
             COALESCE(SUM(commitment_weight), 0), commitment_amount, commitment_period,
             SUM(charge), COUNT(*) FILTER (WHERE charge_status <> 'not_billable' AND charge IS NULL),
             SUM(list_cost),
             SUM(contracted_cost),
             SUM(cache_budget_cost), SUM(cache_budget_charge),
             COUNT(*) FILTER (WHERE response_cache AND provider_request_counted),
 COALESCE(SUM(training_tokens),0),COALESCE(SUM(storage_byte_seconds),0),COALESCE(SUM(cache_token_seconds),0),COALESCE(olp.container_session_totals(jsonb_agg(container_sessions)),'{}'::jsonb),
 bool_or(focus_cost_detail_missing),bool_or(focus_charge_detail_missing),
             COUNT(*) FILTER (WHERE unpriced_cause = 'no_applicable_price'),
             COUNT(*) FILTER (WHERE unpriced_cause = 'missing_price_component'),
             COUNT(*) FILTER (WHERE unpriced_cause = 'incomplete_usage'),
             caller_credential,
             COUNT(*) FILTER (WHERE NOT response_cache AND charge_status <> 'not_billable' AND (caller_credential OR budget_exempt))
        FROM bucketed
       GROUP BY date_trunc('hour', observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',budget_bucket,
                route_slug, provider_id, upstream_model, operation, surface, api_key_id,
                budget_group_id, attribution, end_user_digest, budget_exempt, model_family, estimate_provenance,
                commitment_amount, commitment_period, agent_principal_id, COALESCE(delegation_pair_digest,''), caller_credential
      ON CONFLICT ON CONSTRAINT attempt_usage_hourly_dimensions_key DO UPDATE SET
        focus_cost_detail_missing = attempt_usage_hourly.focus_cost_detail_missing OR EXCLUDED.focus_cost_detail_missing,
        focus_charge_detail_missing = attempt_usage_hourly.focus_charge_detail_missing OR EXCLUDED.focus_charge_detail_missing,
        request_count = attempt_usage_hourly.request_count + EXCLUDED.request_count,
        provider_request_count = attempt_usage_hourly.provider_request_count + EXCLUDED.provider_request_count,
        reconcil_caller_attempts = attempt_usage_hourly.reconcil_caller_attempts + EXCLUDED.reconcil_caller_attempts,
        model_request_count = attempt_usage_hourly.model_request_count + EXCLUDED.model_request_count,
        target_request_count = attempt_usage_hourly.target_request_count + EXCLUDED.target_request_count,
        training_tokens=attempt_usage_hourly.training_tokens+EXCLUDED.training_tokens,
 storage_byte_seconds=attempt_usage_hourly.storage_byte_seconds+EXCLUDED.storage_byte_seconds,
 cache_token_seconds=attempt_usage_hourly.cache_token_seconds+EXCLUDED.cache_token_seconds,
 container_sessions=COALESCE(olp.container_session_totals(jsonb_build_array(attempt_usage_hourly.container_sessions,EXCLUDED.container_sessions)),'{}'::jsonb),
 input_tokens = attempt_usage_hourly.input_tokens + EXCLUDED.input_tokens,
        output_tokens = attempt_usage_hourly.output_tokens + EXCLUDED.output_tokens,
        cached_input_tokens = attempt_usage_hourly.cached_input_tokens + EXCLUDED.cached_input_tokens,
        cache_write_input_tokens = attempt_usage_hourly.cache_write_input_tokens + EXCLUDED.cache_write_input_tokens,
        cache_write_5m_input_tokens = attempt_usage_hourly.cache_write_5m_input_tokens + EXCLUDED.cache_write_5m_input_tokens,
        cache_write_1h_input_tokens = attempt_usage_hourly.cache_write_1h_input_tokens + EXCLUDED.cache_write_1h_input_tokens,
        audio_input_tokens = attempt_usage_hourly.audio_input_tokens + EXCLUDED.audio_input_tokens,
        cached_audio_input_tokens = attempt_usage_hourly.cached_audio_input_tokens + EXCLUDED.cached_audio_input_tokens,
        audio_output_tokens = attempt_usage_hourly.audio_output_tokens + EXCLUDED.audio_output_tokens,
        image_input_tokens = attempt_usage_hourly.image_input_tokens + EXCLUDED.image_input_tokens,
        cached_image_input_tokens = attempt_usage_hourly.cached_image_input_tokens + EXCLUDED.cached_image_input_tokens,
        image_output_tokens = attempt_usage_hourly.image_output_tokens + EXCLUDED.image_output_tokens,
        media_units = attempt_usage_hourly.media_units + EXCLUDED.media_units,
        estimated_cost = CASE
          WHEN attempt_usage_hourly.estimated_cost IS NULL AND EXCLUDED.estimated_cost IS NULL THEN NULL
          ELSE COALESCE(attempt_usage_hourly.estimated_cost, 0) + COALESCE(EXCLUDED.estimated_cost, 0) END,
        request_unpriced_count = attempt_usage_hourly.request_unpriced_count + EXCLUDED.request_unpriced_count,
        provider_unpriced_count = attempt_usage_hourly.provider_unpriced_count + EXCLUDED.provider_unpriced_count,
        model_unpriced_count = attempt_usage_hourly.model_unpriced_count + EXCLUDED.model_unpriced_count,
        target_unpriced_count = attempt_usage_hourly.target_unpriced_count + EXCLUDED.target_unpriced_count,
        unpriced_attempt_count = attempt_usage_hourly.unpriced_attempt_count + EXCLUDED.unpriced_attempt_count,
        no_applicable_price_count = attempt_usage_hourly.no_applicable_price_count + EXCLUDED.no_applicable_price_count,
        missing_price_component_count = attempt_usage_hourly.missing_price_component_count + EXCLUDED.missing_price_component_count,
        incomplete_usage_unpriced_count = attempt_usage_hourly.incomplete_usage_unpriced_count + EXCLUDED.incomplete_usage_unpriced_count,
        request_incomplete_count = attempt_usage_hourly.request_incomplete_count + EXCLUDED.request_incomplete_count,
        provider_incomplete_count = attempt_usage_hourly.provider_incomplete_count + EXCLUDED.provider_incomplete_count,
        model_incomplete_count = attempt_usage_hourly.model_incomplete_count + EXCLUDED.model_incomplete_count,
        target_incomplete_count = attempt_usage_hourly.target_incomplete_count + EXCLUDED.target_incomplete_count,
        currency = COALESCE(attempt_usage_hourly.currency, EXCLUDED.currency),
        estimated_input_tokens = attempt_usage_hourly.estimated_input_tokens + EXCLUDED.estimated_input_tokens,
        estimate_reported_input_tokens = attempt_usage_hourly.estimate_reported_input_tokens + EXCLUDED.estimate_reported_input_tokens,
        estimate_attempt_count = attempt_usage_hourly.estimate_attempt_count + EXCLUDED.estimate_attempt_count,
        commitment_weight = attempt_usage_hourly.commitment_weight + EXCLUDED.commitment_weight,
        commitment_amount = COALESCE(attempt_usage_hourly.commitment_amount, EXCLUDED.commitment_amount),
        commitment_period = COALESCE(attempt_usage_hourly.commitment_period, EXCLUDED.commitment_period),
        charge = CASE
          WHEN attempt_usage_hourly.charge IS NULL AND EXCLUDED.charge IS NULL THEN NULL
          ELSE COALESCE(attempt_usage_hourly.charge, 0) + COALESCE(EXCLUDED.charge, 0) END,
        uncharged_attempt_count = attempt_usage_hourly.uncharged_attempt_count + EXCLUDED.uncharged_attempt_count,
        list_cost = CASE
          WHEN attempt_usage_hourly.list_cost IS NULL AND EXCLUDED.list_cost IS NULL THEN NULL
          ELSE COALESCE(attempt_usage_hourly.list_cost, 0) + COALESCE(EXCLUDED.list_cost, 0) END,
        cache_budget_cost = attempt_usage_hourly.cache_budget_cost + EXCLUDED.cache_budget_cost,
        cache_budget_charge = attempt_usage_hourly.cache_budget_charge + EXCLUDED.cache_budget_charge,
        provider_cache_hit_count = attempt_usage_hourly.provider_cache_hit_count + EXCLUDED.provider_cache_hit_count,
        contracted_cost = CASE
          WHEN attempt_usage_hourly.contracted_cost IS NULL AND EXCLUDED.contracted_cost IS NULL THEN NULL
          ELSE COALESCE(attempt_usage_hourly.contracted_cost, 0) + COALESCE(EXCLUDED.contracted_cost, 0) END
      RETURNING 1
    ), paid AS (
      INSERT INTO olp.retained_paid_code_usage (request_id, charge_complete)
      SELECT expired.request_id, bool_or(expired.charge_status <> 'billing_uncertain' AND expired.charge IS NOT NULL)
        FROM expired JOIN olp.code_attempts a ON a.id = expired.request_id
       WHERE a.paid_binding_id IS NOT NULL AND expired.usage_complete AND expired.estimated_cost IS NOT NULL
       GROUP BY expired.request_id
      ON CONFLICT (request_id) DO UPDATE SET charge_complete = retained_paid_code_usage.charge_complete OR EXCLUDED.charge_complete
    )
    SELECT (SELECT count(*) FROM rolled)::bigint, (SELECT count(*) FROM expired)::bigint`

// rollUpAttemptUsage folds whole expired hours of facts into the hourly table.
// Only hours that have completely passed the usage cutoff are rolled up, so a
// bucket is never half aggregated and half live.
func rollUpAttemptUsage(ctx context.Context, conn *pgx.Conn, cutoff time.Time) (int64, int64, error) {
	var rollups, facts int64
	for {
		if err := ctx.Err(); err != nil {
			return rollups, facts, err
		}
		tx, err := maintenanceBatch(ctx, conn)
		if err != nil {
			return rollups, facts, fmt.Errorf("roll up attempt usage: %w", err)
		}
		var batchRollups, batchFacts int64
		if err = tx.QueryRow(ctx, rollupSQL, cutoff, int64(retentionBatch)).
			Scan(&batchRollups, &batchFacts); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return rollups, facts, fmt.Errorf("roll up attempt usage: %w", err)
		}
		if err = tx.Commit(ctx); err != nil {
			return rollups, facts, fmt.Errorf("roll up attempt usage: %w", err)
		}
		if batchRollups < 0 || batchFacts < 0 {
			return rollups, facts, errors.New("maintenance returned an invalid rollup count")
		}
		rollups += batchRollups
		facts += batchFacts
		if batchFacts < retentionBatch {
			return rollups, facts, nil
		}
	}
}
