pub(super) const PURGE_REQUESTS_SQL: &str = "WITH expired AS ( \
      SELECT id, started_at FROM olp.requests WHERE started_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
    ) DELETE FROM olp.requests request USING expired \
      WHERE request.id = expired.id AND request.started_at = expired.started_at";

pub(super) const PURGE_ANCHORS_SQL: &str = "WITH orphan AS ( \
      SELECT anchor.request_id, anchor.request_started_at FROM olp.usage_request_anchors anchor \
       WHERE anchor.request_started_at < $1 AND NOT EXISTS ( \
         SELECT 1 FROM olp.attempt_usage_facts fact \
          WHERE fact.request_id = anchor.request_id AND fact.request_started_at = anchor.request_started_at \
       ) LIMIT $2 FOR UPDATE OF anchor SKIP LOCKED \
    ) DELETE FROM olp.usage_request_anchors anchor USING orphan \
      WHERE anchor.request_id = orphan.request_id AND anchor.request_started_at = orphan.request_started_at";

pub(super) const GAP_ROLLUP_SQL: &str = "WITH candidates AS ( \
      SELECT id FROM olp.request_metadata_ingestion_gaps \
       WHERE reported_at < $1 \
         AND (deduplication_key IS NULL OR reported_at < now() - make_interval(days => $2::integer, mins => $3::integer)) \
       LIMIT $4 FOR UPDATE SKIP LOCKED \
    ), expired AS ( \
      DELETE FROM olp.request_metadata_ingestion_gaps gap USING candidates WHERE gap.id = candidates.id \
      RETURNING gateway_instance, reason, event_count, certainty, first_observed_at, last_observed_at \
    ), rolled AS ( \
      INSERT INTO olp.request_metadata_gap_hourly \
        (bucket, gateway_instance, reason, event_count, uncertain_gap_count, first_observed_at, last_observed_at) \
      SELECT date_trunc('hour', first_observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', \
             gateway_instance, reason, SUM(event_count), \
             COUNT(*) FILTER (WHERE certainty = 'lower_bound'), \
             MIN(first_observed_at), MAX(last_observed_at) \
        FROM expired \
       GROUP BY date_trunc('hour', first_observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', gateway_instance, reason \
      ON CONFLICT (bucket, gateway_instance, reason) DO UPDATE SET \
        event_count = request_metadata_gap_hourly.event_count + EXCLUDED.event_count, \
        uncertain_gap_count = request_metadata_gap_hourly.uncertain_gap_count + EXCLUDED.uncertain_gap_count, \
        first_observed_at = LEAST(request_metadata_gap_hourly.first_observed_at, EXCLUDED.first_observed_at), \
        last_observed_at = GREATEST(request_metadata_gap_hourly.last_observed_at, EXCLUDED.last_observed_at) \
      RETURNING 1 \
    ) SELECT (SELECT count(*) FROM rolled)::bigint, (SELECT count(*) FROM expired)::bigint";

pub(super) const PURGE_EPOCHS_SQL: &str = "WITH expired AS ( \
      SELECT ctid FROM olp.request_metadata_gateway_epochs \
       WHERE (gracefully_closed_at IS NOT NULL AND gracefully_closed_at < $1) \
          OR (acknowledged_at IS NOT NULL AND acknowledged_at < $1) \
       LIMIT $2 FOR UPDATE SKIP LOCKED \
    ) DELETE FROM olp.request_metadata_gateway_epochs target USING expired WHERE target.ctid = expired.ctid";

pub(super) const PURGE_RECEIPTS_SQL: &str = "WITH expired AS ( \
      SELECT ctid FROM olp.request_metadata_event_receipts \
       WHERE recorded_at < now() - make_interval(days => $1::integer, mins => $2::integer) \
       LIMIT $3 FOR UPDATE SKIP LOCKED \
    ) DELETE FROM olp.request_metadata_event_receipts receipt USING expired WHERE receipt.ctid = expired.ctid";

pub(super) const ROLLUP_USAGE_SQL: &str = "WITH candidates AS ( \
      SELECT ctid FROM olp.attempt_usage_facts \
       WHERE observed_at < date_trunc('hour', $1::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' \
       LIMIT $2 FOR UPDATE SKIP LOCKED \
    ), expired AS ( \
      DELETE FROM olp.attempt_usage_facts fact USING candidates WHERE fact.ctid = candidates.ctid \
      RETURNING request_id, usage_complete, route_slug, provider_id, upstream_model, operation, surface, api_key_id, \
                budget_group_id, observed_at, input_tokens, output_tokens, cached_input_tokens, \
                cache_write_input_tokens, cache_write_5m_input_tokens, cache_write_1h_input_tokens, \
                audio_input_tokens, cached_audio_input_tokens, audio_output_tokens, \
                image_input_tokens, cached_image_input_tokens, image_output_tokens, \
                media_units, estimated_cost, currency, charge_status, unpriced, unpriced_cause, \
                request_counted, provider_request_counted, model_request_counted, target_request_counted, \
                request_unpriced_counted, provider_unpriced_counted, model_unpriced_counted, target_unpriced_counted, \
                request_incomplete_counted, provider_incomplete_counted, model_incomplete_counted, target_incomplete_counted, \
                attribution, end_user_digest, budget_exempt, caller_credential, agent_principal_id, delegation_pair_digest, \
                usage_observed, estimated_input_tokens, estimate_provenance, model_family, \
                commitment_weight, commitment_amount, commitment_period, charge, list_cost, contracted_cost, \
                cache_budget_cost, cache_budget_charge, response_cache, training_tokens, storage_byte_seconds, \
                cache_token_seconds, container_sessions, \
                charge_status <> 'not_billable' AND (NOT usage_complete OR unpriced OR NOT EXISTS( \
                  SELECT 1 FROM olp.commitment_usage u WHERE u.attempt_id = fact.attempt_id)) AS focus_cost_detail_missing, \
                charge_status <> 'not_billable' AS focus_charge_detail_missing \
    ), rolled AS ( \
      INSERT INTO olp.attempt_usage_hourly \
        (bucket, budget_bucket, route_slug, provider_id, upstream_model, operation, surface, api_key_id, \
         budget_group_id, attribution, end_user_digest, budget_exempt, agent_principal_id, delegation_pair_digest, \
         request_count, provider_request_count, model_request_count, target_request_count, \
         input_tokens, output_tokens, cached_input_tokens, cache_write_input_tokens, \
         cache_write_5m_input_tokens, cache_write_1h_input_tokens, audio_input_tokens, cached_audio_input_tokens, \
         audio_output_tokens, image_input_tokens, cached_image_input_tokens, image_output_tokens, media_units, \
         estimated_cost, request_unpriced_count, provider_unpriced_count, model_unpriced_count, target_unpriced_count, \
         unpriced_attempt_count, request_incomplete_count, provider_incomplete_count, model_incomplete_count, \
         target_incomplete_count, currency, model_family, estimate_provenance, estimated_input_tokens, \
         estimate_reported_input_tokens, estimate_attempt_count, commitment_weight, commitment_amount, \
         commitment_period, charge, uncharged_attempt_count, list_cost, contracted_cost, cache_budget_cost, \
         cache_budget_charge, provider_cache_hit_count, training_tokens, storage_byte_seconds, cache_token_seconds, \
         container_sessions, focus_cost_detail_missing, focus_charge_detail_missing, \
         no_applicable_price_count, missing_price_component_count, incomplete_usage_unpriced_count, \
         caller_credential, reconcil_caller_attempts) \
      SELECT date_trunc('hour', observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', olp.budget_bucket(observed_at), \
             route_slug, provider_id, upstream_model, operation, surface, api_key_id, \
             budget_group_id, attribution, end_user_digest, budget_exempt, agent_principal_id, COALESCE(delegation_pair_digest, ''), \
             COUNT(*) FILTER (WHERE request_counted), COUNT(*) FILTER (WHERE provider_request_counted), \
             COUNT(*) FILTER (WHERE model_request_counted), COUNT(*) FILTER (WHERE target_request_counted), \
             COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(cached_input_tokens), 0), \
             COALESCE(SUM(cache_write_input_tokens), 0), COALESCE(SUM(cache_write_5m_input_tokens), 0), \
             COALESCE(SUM(cache_write_1h_input_tokens), 0), COALESCE(SUM(audio_input_tokens), 0), \
             COALESCE(SUM(cached_audio_input_tokens), 0), COALESCE(SUM(audio_output_tokens), 0), \
             COALESCE(SUM(image_input_tokens), 0), COALESCE(SUM(cached_image_input_tokens), 0), \
             COALESCE(SUM(image_output_tokens), 0), COALESCE(SUM(media_units), 0), SUM(estimated_cost), \
             COUNT(*) FILTER (WHERE request_unpriced_counted), COUNT(*) FILTER (WHERE provider_unpriced_counted), \
             COUNT(*) FILTER (WHERE model_unpriced_counted), COUNT(*) FILTER (WHERE target_unpriced_counted), \
             COUNT(*) FILTER (WHERE charge_status <> 'not_billable' AND unpriced), \
             COUNT(*) FILTER (WHERE request_incomplete_counted), COUNT(*) FILTER (WHERE provider_incomplete_counted), \
             COUNT(*) FILTER (WHERE model_incomplete_counted), COUNT(*) FILTER (WHERE target_incomplete_counted), MAX(currency), \
             model_family, estimate_provenance, \
             COALESCE(SUM(estimated_input_tokens) FILTER (WHERE usage_observed AND input_tokens IS NOT NULL AND estimated_input_tokens IS NOT NULL), 0), \
             COALESCE(SUM(input_tokens) FILTER (WHERE usage_observed AND input_tokens IS NOT NULL AND estimated_input_tokens IS NOT NULL), 0), \
             COUNT(*) FILTER (WHERE usage_observed AND input_tokens IS NOT NULL AND estimated_input_tokens IS NOT NULL), \
             COALESCE(SUM(commitment_weight), 0), commitment_amount, commitment_period, \
             SUM(charge), COUNT(*) FILTER (WHERE charge_status <> 'not_billable' AND charge IS NULL), \
             SUM(list_cost), SUM(contracted_cost), SUM(cache_budget_cost), SUM(cache_budget_charge), \
             COUNT(*) FILTER (WHERE response_cache AND provider_request_counted), \
             COALESCE(SUM(training_tokens), 0), COALESCE(SUM(storage_byte_seconds), 0), COALESCE(SUM(cache_token_seconds), 0), \
             COALESCE(olp.container_session_totals(jsonb_agg(container_sessions)), '{}'::jsonb), \
             bool_or(focus_cost_detail_missing), bool_or(focus_charge_detail_missing), \
             COUNT(*) FILTER (WHERE unpriced_cause = 'no_applicable_price'), \
             COUNT(*) FILTER (WHERE unpriced_cause = 'missing_price_component'), \
             COUNT(*) FILTER (WHERE unpriced_cause = 'incomplete_usage'), \
             caller_credential, \
             COUNT(*) FILTER (WHERE NOT response_cache AND charge_status <> 'not_billable' AND (caller_credential OR budget_exempt)) \
        FROM expired \
       GROUP BY date_trunc('hour', observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', olp.budget_bucket(observed_at), \
                route_slug, provider_id, upstream_model, operation, surface, api_key_id, \
                budget_group_id, attribution, end_user_digest, budget_exempt, model_family, estimate_provenance, \
                commitment_amount, commitment_period, agent_principal_id, COALESCE(delegation_pair_digest, ''), caller_credential \
      ON CONFLICT ON CONSTRAINT attempt_usage_hourly_dimensions_key DO UPDATE SET \
        focus_cost_detail_missing = attempt_usage_hourly.focus_cost_detail_missing OR EXCLUDED.focus_cost_detail_missing, \
        focus_charge_detail_missing = attempt_usage_hourly.focus_charge_detail_missing OR EXCLUDED.focus_charge_detail_missing, \
        request_count = attempt_usage_hourly.request_count + EXCLUDED.request_count, \
        provider_request_count = attempt_usage_hourly.provider_request_count + EXCLUDED.provider_request_count, \
        reconcil_caller_attempts = attempt_usage_hourly.reconcil_caller_attempts + EXCLUDED.reconcil_caller_attempts, \
        model_request_count = attempt_usage_hourly.model_request_count + EXCLUDED.model_request_count, \
        target_request_count = attempt_usage_hourly.target_request_count + EXCLUDED.target_request_count, \
        training_tokens = attempt_usage_hourly.training_tokens + EXCLUDED.training_tokens, \
        storage_byte_seconds = attempt_usage_hourly.storage_byte_seconds + EXCLUDED.storage_byte_seconds, \
        cache_token_seconds = attempt_usage_hourly.cache_token_seconds + EXCLUDED.cache_token_seconds, \
        container_sessions = COALESCE(olp.container_session_totals(jsonb_build_array(attempt_usage_hourly.container_sessions, EXCLUDED.container_sessions)), '{}'::jsonb), \
        input_tokens = attempt_usage_hourly.input_tokens + EXCLUDED.input_tokens, \
        output_tokens = attempt_usage_hourly.output_tokens + EXCLUDED.output_tokens, \
        cached_input_tokens = attempt_usage_hourly.cached_input_tokens + EXCLUDED.cached_input_tokens, \
        cache_write_input_tokens = attempt_usage_hourly.cache_write_input_tokens + EXCLUDED.cache_write_input_tokens, \
        cache_write_5m_input_tokens = attempt_usage_hourly.cache_write_5m_input_tokens + EXCLUDED.cache_write_5m_input_tokens, \
        cache_write_1h_input_tokens = attempt_usage_hourly.cache_write_1h_input_tokens + EXCLUDED.cache_write_1h_input_tokens, \
        audio_input_tokens = attempt_usage_hourly.audio_input_tokens + EXCLUDED.audio_input_tokens, \
        cached_audio_input_tokens = attempt_usage_hourly.cached_audio_input_tokens + EXCLUDED.cached_audio_input_tokens, \
        audio_output_tokens = attempt_usage_hourly.audio_output_tokens + EXCLUDED.audio_output_tokens, \
        image_input_tokens = attempt_usage_hourly.image_input_tokens + EXCLUDED.image_input_tokens, \
        cached_image_input_tokens = attempt_usage_hourly.cached_image_input_tokens + EXCLUDED.cached_image_input_tokens, \
        image_output_tokens = attempt_usage_hourly.image_output_tokens + EXCLUDED.image_output_tokens, \
        media_units = attempt_usage_hourly.media_units + EXCLUDED.media_units, \
        estimated_cost = CASE WHEN attempt_usage_hourly.estimated_cost IS NULL AND EXCLUDED.estimated_cost IS NULL THEN NULL ELSE COALESCE(attempt_usage_hourly.estimated_cost, 0) + COALESCE(EXCLUDED.estimated_cost, 0) END, \
        request_unpriced_count = attempt_usage_hourly.request_unpriced_count + EXCLUDED.request_unpriced_count, \
        provider_unpriced_count = attempt_usage_hourly.provider_unpriced_count + EXCLUDED.provider_unpriced_count, \
        model_unpriced_count = attempt_usage_hourly.model_unpriced_count + EXCLUDED.model_unpriced_count, \
        target_unpriced_count = attempt_usage_hourly.target_unpriced_count + EXCLUDED.target_unpriced_count, \
        unpriced_attempt_count = attempt_usage_hourly.unpriced_attempt_count + EXCLUDED.unpriced_attempt_count, \
        no_applicable_price_count = attempt_usage_hourly.no_applicable_price_count + EXCLUDED.no_applicable_price_count, \
        missing_price_component_count = attempt_usage_hourly.missing_price_component_count + EXCLUDED.missing_price_component_count, \
        incomplete_usage_unpriced_count = attempt_usage_hourly.incomplete_usage_unpriced_count + EXCLUDED.incomplete_usage_unpriced_count, \
        request_incomplete_count = attempt_usage_hourly.request_incomplete_count + EXCLUDED.request_incomplete_count, \
        provider_incomplete_count = attempt_usage_hourly.provider_incomplete_count + EXCLUDED.provider_incomplete_count, \
        model_incomplete_count = attempt_usage_hourly.model_incomplete_count + EXCLUDED.model_incomplete_count, \
        target_incomplete_count = attempt_usage_hourly.target_incomplete_count + EXCLUDED.target_incomplete_count, \
        currency = COALESCE(attempt_usage_hourly.currency, EXCLUDED.currency), \
        estimated_input_tokens = attempt_usage_hourly.estimated_input_tokens + EXCLUDED.estimated_input_tokens, \
        estimate_reported_input_tokens = attempt_usage_hourly.estimate_reported_input_tokens + EXCLUDED.estimate_reported_input_tokens, \
        estimate_attempt_count = attempt_usage_hourly.estimate_attempt_count + EXCLUDED.estimate_attempt_count, \
        commitment_weight = attempt_usage_hourly.commitment_weight + EXCLUDED.commitment_weight, \
        commitment_amount = COALESCE(attempt_usage_hourly.commitment_amount, EXCLUDED.commitment_amount), \
        commitment_period = COALESCE(attempt_usage_hourly.commitment_period, EXCLUDED.commitment_period), \
        charge = CASE WHEN attempt_usage_hourly.charge IS NULL AND EXCLUDED.charge IS NULL THEN NULL ELSE COALESCE(attempt_usage_hourly.charge, 0) + COALESCE(EXCLUDED.charge, 0) END, \
        uncharged_attempt_count = attempt_usage_hourly.uncharged_attempt_count + EXCLUDED.uncharged_attempt_count, \
        list_cost = CASE WHEN attempt_usage_hourly.list_cost IS NULL AND EXCLUDED.list_cost IS NULL THEN NULL ELSE COALESCE(attempt_usage_hourly.list_cost, 0) + COALESCE(EXCLUDED.list_cost, 0) END, \
        cache_budget_cost = attempt_usage_hourly.cache_budget_cost + EXCLUDED.cache_budget_cost, \
        cache_budget_charge = attempt_usage_hourly.cache_budget_charge + EXCLUDED.cache_budget_charge, \
        provider_cache_hit_count = attempt_usage_hourly.provider_cache_hit_count + EXCLUDED.provider_cache_hit_count, \
        contracted_cost = CASE WHEN attempt_usage_hourly.contracted_cost IS NULL AND EXCLUDED.contracted_cost IS NULL THEN NULL ELSE COALESCE(attempt_usage_hourly.contracted_cost, 0) + COALESCE(EXCLUDED.contracted_cost, 0) END \
      RETURNING 1 \
    ), paid AS ( \
      INSERT INTO olp.retained_paid_code_usage (request_id, charge_complete) \
      SELECT expired.request_id, bool_or(expired.charge_status <> 'billing_uncertain' AND expired.charge IS NOT NULL) \
        FROM expired JOIN olp.code_attempts a ON a.id = expired.request_id \
       WHERE a.paid_binding_id IS NOT NULL AND expired.usage_complete AND expired.estimated_cost IS NOT NULL \
       GROUP BY expired.request_id \
      ON CONFLICT (request_id) DO UPDATE SET charge_complete = retained_paid_code_usage.charge_complete OR EXCLUDED.charge_complete \
    ) SELECT (SELECT count(*) FROM rolled)::bigint, (SELECT count(*) FROM expired)::bigint";
