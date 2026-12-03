DROP TRIGGER export_request_metadata ON olp.requests;
DROP FUNCTION olp.export_request_metadata();

ALTER TABLE olp.export_pending ADD COLUMN resolved_outcome text;

CREATE FUNCTION olp.enqueue_export(p_stream text, p_source uuid, p_project uuid, p_route text,
 p_outcome text, p_occurred timestamptz, p_payload jsonb, filtered_only boolean) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE record_id uuid;
BEGIN
 INSERT INTO olp.export_records(id,stream,source_id,project_id,route,outcome,occurred_at,payload)
 SELECT gen_random_uuid(),p_stream,p_source,p_project,p_route,p_outcome,p_occurred,p_payload
 WHERE EXISTS (SELECT 1 FROM olp.export_sinks s WHERE (NOT filtered_only OR s.filter?'outcome')
              AND olp.export_sink_accepts(s,p_stream,p_project,p_route,p_outcome,p_payload))
 ON CONFLICT(stream,source_id) DO NOTHING RETURNING id INTO record_id;
 IF record_id IS NULL THEN
  IF NOT filtered_only THEN RETURN; END IF;
  SELECT r.id INTO record_id FROM olp.export_records r
   WHERE r.stream=p_stream AND r.source_id=p_source AND r.outcome='pending';
  IF record_id IS NULL THEN RETURN; END IF;
 END IF;
 INSERT INTO olp.export_pending(sink_id,record_id,resolved_outcome)
 SELECT s.id,record_id,CASE WHEN filtered_only THEN p_outcome END FROM olp.export_sinks s
 WHERE (NOT filtered_only OR s.filter?'outcome')
   AND olp.export_sink_accepts(s,p_stream,p_project,p_route,p_outcome,p_payload)
 ON CONFLICT DO NOTHING;
END $$;

CREATE OR REPLACE FUNCTION olp.enqueue_export(p_stream text, p_source uuid, p_project uuid, p_route text,
 p_outcome text, p_occurred timestamptz, p_payload jsonb) RETURNS void LANGUAGE sql AS $$
 SELECT olp.enqueue_export(p_stream,p_source,p_project,p_route,p_outcome,p_occurred,p_payload,false)
$$;

CREATE FUNCTION olp.export_request_streams(v_request olp.requests, p_event_id uuid, finalizing boolean) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE owning_project uuid; body jsonb; v_project uuid; v_outcome text; v_attempt record; v_rollup record; v_meter record;
BEGIN
 IF v_request.completed_at IS NOT NULL AND EXISTS (SELECT 1 FROM olp.managed_export_sinks WHERE enabled AND retired_at IS NULL AND streams && ARRAY['requests','guardrail_decisions']::text[]) THEN
    SELECT project_id INTO owning_project FROM olp.api_keys WHERE id=v_request.api_key_id;
    body := jsonb_build_object('trace_id',encode(v_request.trace_id,'hex'),'request_id',v_request.id,'route',v_request.route_slug,'operation',v_request.operation,
      'surface',v_request.surface,'started_at',v_request.started_at,'completed_at',v_request.completed_at,
      'status_code',v_request.status_code,'error_class',v_request.error_class,'latency_ms',v_request.total_latency_ms,
      'first_byte_ms',v_request.first_byte_ms,'attempt_count',v_request.attempt_count,'origin',v_request.origin);
    PERFORM olp.enqueue_managed_export('requests',owning_project,body);
    IF jsonb_array_length(v_request.guardrail_decisions)>0 THEN
      PERFORM olp.enqueue_managed_export('guardrail_decisions',owning_project,jsonb_build_object('request_id',v_request.id,'decisions',v_request.guardrail_decisions));
    END IF;
 END IF;
 IF NOT EXISTS (SELECT 1 FROM olp.export_sinks WHERE enabled AND streams && ARRAY['requests','attempts','guardrail_decisions','metering','usage_rollups']::text[]) THEN RETURN; END IF;
 SELECT COALESCE((SELECT project_id FROM olp.api_keys WHERE id=v_request.api_key_id),
                 (SELECT project_id FROM olp.routes WHERE slug=v_request.route_slug)) INTO v_project;
 v_outcome := CASE WHEN v_request.completed_at IS NULL THEN 'pending' WHEN v_request.error_class IS NULL AND v_request.status_code BETWEEN 200 AND 299 THEN 'success' ELSE 'failure' END;
 IF v_request.completed_at IS NOT NULL AND EXISTS (SELECT 1 FROM olp.export_sinks WHERE enabled AND streams && ARRAY['requests','attempts','guardrail_decisions']::text[]) THEN
 PERFORM olp.enqueue_export('requests',v_request.id,v_project,v_request.route_slug,v_outcome,v_request.completed_at,to_jsonb(v_request) || jsonb_build_object('trace_id', encode(v_request.trace_id,'hex')));
 IF jsonb_array_length(v_request.guardrail_decisions)>0 THEN
  PERFORM olp.enqueue_export('guardrail_decisions',v_request.id,v_project,v_request.route_slug,v_outcome,v_request.completed_at,
   jsonb_build_object('request_id',v_request.id,'decisions',v_request.guardrail_decisions));
 END IF;
 FOR v_attempt IN SELECT a.* FROM olp.attempts a WHERE a.request_id=v_request.id AND a.request_started_at=v_request.started_at ORDER BY a.ordinal LOOP
  PERFORM olp.enqueue_export('attempts',v_attempt.id,v_project,v_request.route_slug,
   CASE WHEN v_attempt.error_class IS NULL AND v_attempt.status_code BETWEEN 200 AND 299 THEN 'success' ELSE 'failure' END,
   COALESCE(v_attempt.completed_at,v_attempt.started_at),to_jsonb(v_attempt) || jsonb_build_object('trace_id', encode(v_request.trace_id,'hex')));
 END LOOP;
 END IF;
 FOR v_meter IN
  SELECT f.attempt_id,f.route_slug,f.observed_at,
   COALESCE(k.project_id,pr.project_id,rt.project_id) AS consumer,
   CASE WHEN v_request.completed_at IS NULL THEN 'pending' WHEN a.id IS NULL OR (a.error_class IS NULL AND a.status_code BETWEEN 200 AND 299)
        THEN 'success' ELSE 'failure' END AS attempt_outcome,
   jsonb_build_object(
    'attempt_id',f.attempt_id,'request_id',f.request_id,'observed_at',f.observed_at,
    'project_id',COALESCE(k.project_id,pr.project_id,rt.project_id),
    'api_key_id',f.api_key_id,'route',f.route_slug,'provider_id',f.provider_id,
    'upstream_model',f.upstream_model,'operation',f.operation,'surface',f.surface,
    'input_tokens',f.input_tokens,'output_tokens',f.output_tokens,
    'cached_input_tokens',f.cached_input_tokens,'cache_write_input_tokens',f.cache_write_input_tokens,
    'cache_write_5m_input_tokens',f.cache_write_5m_input_tokens,'cache_write_1h_input_tokens',f.cache_write_1h_input_tokens,
    'audio_input_tokens',f.audio_input_tokens,'cached_audio_input_tokens',f.cached_audio_input_tokens,
    'audio_output_tokens',f.audio_output_tokens,
    'image_input_tokens',f.image_input_tokens,'cached_image_input_tokens',f.cached_image_input_tokens,
    'image_output_tokens',f.image_output_tokens,
    'invocation_count',f.invocation_count,'training_tokens',f.training_tokens,'storage_byte_seconds',f.storage_byte_seconds::text,'cache_token_seconds',f.cache_token_seconds::text,'container_sessions',f.container_sessions,
    'media_units',f.media_units::text,'tool_calls',f.tool_calls,'batch',f.batch,
    'cost',f.estimated_cost::text,'charge',f.charge::text,'list_cost',f.list_cost::text,
    'currency',btrim(f.currency),'pricing_revision_id',f.pricing_revision_id,
    'rate_card_revision_id',f.rate_card_revision_id,'discount_id',f.discount_id,
    'commitment_weight',f.commitment_weight::text,
    'attribution',f.attribution,'end_user_digest',f.end_user_digest) AS payload
  FROM olp.attempt_usage_facts f
  LEFT JOIN olp.attempts a ON a.id=f.attempt_id
  LEFT JOIN olp.api_keys k ON k.id=f.api_key_id
  LEFT JOIN olp.providers pr ON pr.id=f.provider_id
  LEFT JOIN olp.routes rt ON rt.slug=f.route_slug
  WHERE f.event_id=p_event_id AND f.charge_status='billable' AND f.usage_complete
   AND (f.estimated_cost IS NOT NULL OR f.charge IS NOT NULL)
 LOOP
  PERFORM olp.enqueue_export('metering',v_meter.attempt_id,v_meter.consumer,v_meter.route_slug,
   v_meter.attempt_outcome,v_meter.observed_at,v_meter.payload,finalizing);
 END LOOP;
 FOR v_rollup IN
  SELECT md5(jsonb_build_array(p_event_id,f.provider_id,f.route_slug,f.upstream_model,f.operation,f.surface,f.api_key_id,
   f.budget_group_id,f.attribution,f.model_family,f.estimate_provenance,f.end_user_digest,f.budget_exempt,f.currency,
   f.commitment_amount,f.commitment_period,
   date_trunc('hour',f.observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',olp.budget_bucket(f.observed_at))::text)::uuid AS source_id,
   max(f.observed_at) AS observed_at,
   jsonb_build_object('kind','delta','event_id',p_event_id,'bucket',date_trunc('hour',f.observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
    'budget_bucket',olp.budget_bucket(f.observed_at),'project_id',v_project,'route',f.route_slug,'provider_id',f.provider_id,
    'upstream_model',f.upstream_model,'operation',f.operation,'surface',f.surface,'api_key_id',f.api_key_id,'budget_group_id',f.budget_group_id,
    'model_family',f.model_family,'estimate_provenance',f.estimate_provenance,
    'attribution',f.attribution,'end_user_digest',f.end_user_digest,'budget_exempt',f.budget_exempt,
    'commitment_amount',f.commitment_amount::text,'commitment_period',f.commitment_period,
    'request_count',sum(f.request_counted::integer),'provider_request_count',sum(f.provider_request_counted::integer),
    'model_request_count',sum(f.model_request_counted::integer),'target_request_count',sum(f.target_request_counted::integer),
    'request_unpriced_count',sum(f.request_unpriced_counted::integer),'provider_unpriced_count',sum(f.provider_unpriced_counted::integer),
    'model_unpriced_count',sum(f.model_unpriced_counted::integer),'target_unpriced_count',sum(f.target_unpriced_counted::integer),
    'request_incomplete_count',sum(f.request_incomplete_counted::integer),'provider_incomplete_count',sum(f.provider_incomplete_counted::integer),
    'model_incomplete_count',sum(f.model_incomplete_counted::integer),'target_incomplete_count',sum(f.target_incomplete_counted::integer),
    'attempt_count',count(*),'input_tokens',sum(f.input_tokens),'output_tokens',sum(f.output_tokens),
    'cached_input_tokens',sum(f.cached_input_tokens),'cache_write_input_tokens',sum(f.cache_write_input_tokens),
    'cache_write_5m_input_tokens',sum(f.cache_write_5m_input_tokens),'cache_write_1h_input_tokens',sum(f.cache_write_1h_input_tokens),
    'audio_input_tokens',sum(f.audio_input_tokens),'cached_audio_input_tokens',sum(f.cached_audio_input_tokens),
    'audio_output_tokens',sum(f.audio_output_tokens),
    'image_input_tokens',sum(f.image_input_tokens),'cached_image_input_tokens',sum(f.cached_image_input_tokens),
    'image_output_tokens',sum(f.image_output_tokens),
    'media_units',sum(f.media_units)::text,'estimated_cost',sum(f.estimated_cost)::text,'currency',f.currency,
    'commitment_weight',sum(f.commitment_weight)::text) ||
   jsonb_build_object('training_tokens',sum(f.training_tokens),'storage_byte_seconds',sum(f.storage_byte_seconds)::text,'cache_token_seconds',sum(f.cache_token_seconds)::text,'container_sessions',olp.container_session_totals(jsonb_agg(f.container_sessions))) ||
   jsonb_build_object('charge',sum(f.charge)::text,
    'uncharged_attempt_count',count(*) FILTER(WHERE f.charge_status<>'not_billable' AND f.charge IS NULL),
    'estimated_input_tokens',sum(CASE WHEN f.usage_observed AND f.input_tokens IS NOT NULL AND f.estimated_input_tokens IS NOT NULL THEN f.estimated_input_tokens ELSE 0 END)::text,
    'estimate_reported_input_tokens',sum(CASE WHEN f.usage_observed AND f.input_tokens IS NOT NULL AND f.estimated_input_tokens IS NOT NULL THEN f.input_tokens ELSE 0 END)::text,
    'estimate_attempt_count',sum(CASE WHEN f.usage_observed AND f.input_tokens IS NOT NULL AND f.estimated_input_tokens IS NOT NULL THEN 1 ELSE 0 END),
    'unpriced_attempt_count',count(*) FILTER(WHERE f.charge_status<>'not_billable' AND f.unpriced),
    'incomplete_attempt_count',count(*) FILTER(WHERE f.charge_status<>'not_billable' AND NOT f.usage_complete)) AS payload
  FROM olp.attempt_usage_facts f WHERE f.event_id=p_event_id
  GROUP BY f.provider_id,f.route_slug,f.upstream_model,f.operation,f.surface,f.api_key_id,f.budget_group_id,f.attribution,
   f.model_family,f.estimate_provenance,f.end_user_digest,f.budget_exempt,f.currency,f.commitment_amount,f.commitment_period,
   date_trunc('hour',f.observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',olp.budget_bucket(f.observed_at)
 LOOP
  PERFORM olp.enqueue_export('usage_rollups',v_rollup.source_id,v_project,v_request.route_slug,v_outcome,v_rollup.observed_at,v_rollup.payload,finalizing);
 END LOOP;
END $$;

CREATE OR REPLACE FUNCTION olp.export_accounted_request() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE v_request olp.requests%ROWTYPE;
BEGIN
 IF NEW.status<>'fact_persisted' OR OLD.status='fact_persisted' THEN RETURN NEW; END IF;
 IF NOT EXISTS(SELECT 1 FROM olp.export_sinks WHERE enabled AND streams && ARRAY['requests','attempts','usage_rollups','guardrail_decisions','metering','focus']::text[])
    AND NOT EXISTS(SELECT 1 FROM olp.managed_export_sinks WHERE enabled AND retired_at IS NULL AND streams && ARRAY['requests','guardrail_decisions']::text[])
 THEN RETURN NEW; END IF;
 IF EXISTS(SELECT 1 FROM olp.export_sinks WHERE enabled AND 'focus' = ANY(streams)) THEN
  INSERT INTO olp.focus_dirty_days(day,version)
  SELECT dirty.day,nextval('olp.focus_dirty_version')
  FROM (
   SELECT (f.observed_at AT TIME ZONE 'UTC')::date AS day
   FROM olp.attempt_usage_facts f WHERE f.event_id=NEW.event_id
   UNION
   SELECT d.day
   FROM olp.attempt_usage_facts f
   CROSS JOIN LATERAL (
    SELECT generate_series(
     date_trunc(f.commitment_period,f.observed_at AT TIME ZONE 'UTC')::date,
     least((date_trunc(f.commitment_period,f.observed_at AT TIME ZONE 'UTC')
            + ('1 '||f.commitment_period)::interval)::date - 1,
           (now() AT TIME ZONE 'UTC')::date),
     '1 day'::interval)::date AS day
   ) d WHERE f.event_id=NEW.event_id AND f.commitment_period IS NOT NULL
  ) dirty ORDER BY dirty.day
  ON CONFLICT (day) DO UPDATE SET version=nextval('olp.focus_dirty_version');
 END IF;
 SELECT r.* INTO v_request FROM olp.requests r WHERE r.id=NEW.request_id;
 IF FOUND THEN PERFORM olp.export_request_streams(v_request, NEW.event_id, false); END IF;
 RETURN NEW;
END $$;
