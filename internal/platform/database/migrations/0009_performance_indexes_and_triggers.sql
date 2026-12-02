CREATE INDEX IF NOT EXISTS prices_lookup_idx
    ON olp.prices USING btree (provider_kind, model, operation);

CREATE INDEX IF NOT EXISTS request_metadata_ingestion_gaps_observed_idx
    ON olp.request_metadata_ingestion_gaps USING btree (last_observed_at DESC, first_observed_at);

CREATE INDEX IF NOT EXISTS request_metadata_gateway_epochs_region_idx
    ON olp.request_metadata_gateway_epochs USING btree (region)
    WHERE (region IS NOT NULL);

CREATE INDEX IF NOT EXISTS attempt_usage_facts_agent_principal_idx
    ON olp.attempt_usage_facts USING btree (agent_principal_id, observed_at DESC)
    WHERE (agent_principal_id IS NOT NULL);

CREATE INDEX IF NOT EXISTS attempt_usage_facts_budget_group_idx
    ON olp.attempt_usage_facts USING btree (budget_group_id, observed_at DESC)
    WHERE (budget_group_id IS NOT NULL);

CREATE INDEX IF NOT EXISTS attempt_usage_hourly_budget_group_idx
    ON olp.attempt_usage_hourly USING btree (budget_group_id, budget_bucket)
    WHERE (budget_group_id IS NOT NULL);

CREATE INDEX IF NOT EXISTS attempt_usage_hourly_bucket_idx
    ON olp.attempt_usage_hourly USING btree (bucket DESC);

CREATE INDEX IF NOT EXISTS execution_debits_settled_closed_at_idx
    ON olp.execution_debits USING btree (closed_at)
    WHERE (kind IN ('tool', 'agent') AND state = 'settled');

CREATE INDEX IF NOT EXISTS replays_expires_at_idx
    ON olp.replays USING btree (expires_at);

CREATE INDEX IF NOT EXISTS requests_api_key_started_at_idx
    ON olp.requests USING btree (api_key_id, started_at DESC)
    WHERE (api_key_id IS NOT NULL);

CREATE INDEX IF NOT EXISTS requests_started_at_id_idx
    ON olp.requests USING btree (started_at DESC, id DESC);

CREATE OR REPLACE FUNCTION olp.export_request_metadata() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE owning_project uuid; body jsonb;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM olp.managed_export_sinks WHERE enabled AND retired_at IS NULL) THEN
        RETURN NEW;
    END IF;
    SELECT project_id INTO owning_project FROM olp.api_keys WHERE id=NEW.api_key_id;
    body := jsonb_build_object('request_id',NEW.id,'route',NEW.route_slug,'operation',NEW.operation,
      'surface',NEW.surface,'started_at',NEW.started_at,'completed_at',NEW.completed_at,
      'status_code',NEW.status_code,'error_class',NEW.error_class,'latency_ms',NEW.total_latency_ms,
      'first_byte_ms',NEW.first_byte_ms,'attempt_count',NEW.attempt_count,'origin',NEW.origin);
    PERFORM olp.enqueue_managed_export('requests',owning_project,body);
    IF jsonb_array_length(NEW.guardrail_decisions)>0 THEN
      PERFORM olp.enqueue_managed_export('guardrail_decisions',owning_project,jsonb_build_object('request_id',NEW.id,'decisions',NEW.guardrail_decisions));
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION olp.export_attempt_metadata() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE owning_project uuid;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM olp.managed_export_sinks WHERE enabled AND retired_at IS NULL) THEN
        RETURN NEW;
    END IF;
    SELECT project_id INTO owning_project FROM olp.api_keys WHERE id=NEW.api_key_id;
    PERFORM olp.enqueue_managed_export('attempts',owning_project,jsonb_build_object(
      'attempt_id',NEW.attempt_id,'request_id',NEW.request_id,'route',NEW.route_slug,
      'operation',NEW.operation,'surface',NEW.surface,'observed_at',NEW.observed_at,
      'charge_status',NEW.charge_status,'usage_complete',NEW.usage_complete,
      'input_tokens',NEW.input_tokens,'output_tokens',NEW.output_tokens,'cached_input_tokens',NEW.cached_input_tokens,
      'cost',NEW.estimated_cost::text,'currency',NEW.currency,'unpriced',NEW.unpriced));
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION olp.capture_commitment_usage() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE s olp.commitment_schedules; pid uuid; started timestamptz; consumer uuid; cname text; doc jsonb;
BEGIN
 IF NEW.commitment_schedule_id IS NULL
    AND NOT EXISTS (SELECT 1 FROM olp.commitment_schedules WHERE provider_id=NEW.provider_id) THEN
  RETURN NEW;
 END IF;
 SELECT COALESCE(a.started_at,NEW.observed_at) INTO started FROM olp.attempts a WHERE a.id=NEW.attempt_id;
 started:=COALESCE(started,NEW.observed_at);
 SELECT * INTO s FROM olp.commitment_schedules WHERE id=NEW.commitment_schedule_id;
 IF s.id IS NULL THEN
  SELECT * INTO s FROM olp.commitment_schedules WHERE provider_id=NEW.provider_id AND effective_at<=started
   AND (ends_at IS NULL OR ends_at>started) ORDER BY effective_at DESC LIMIT 1;
 END IF;
 IF s.id IS NULL THEN RETURN NEW; END IF;
 NEW.commitment_schedule_id:=s.id;
 NEW.commitment_bucket:=COALESCE(NEW.commitment_bucket,olp.commitment_bucket(s.period,started));
 pid:=olp.ensure_commitment_period(s.id,NEW.commitment_bucket);
 SELECT COALESCE(k.project_id,s.project_id,r.project_id) INTO consumer
 FROM (SELECT 1) x LEFT JOIN olp.api_keys k ON k.id=NEW.api_key_id LEFT JOIN olp.routes r ON r.slug=NEW.route_slug;
 SELECT name INTO cname FROM olp.projects WHERE id=consumer;
 doc:=olp.commitment_fact_payload(NEW)||jsonb_build_object('consumer',consumer,'consumer_name',cname,
  'connection_name',s.provider_name,'provider_kind',s.provider_kind,'vendor_id',s.vendor_id,'provider_project',s.project_id);
 INSERT INTO olp.commitment_usage(attempt_id,period_id,observed_at,weight,eligible,complete,payload)
 VALUES(NEW.attempt_id,pid,NEW.observed_at,COALESCE(NEW.commitment_weight,0),
  NOT NEW.caller_credential AND NOT NEW.budget_exempt AND NEW.charge_status='billable' AND NEW.usage_complete AND NEW.estimated_cost IS NOT NULL,
  NEW.charge_status='not_billable' OR (NEW.usage_complete AND NOT NEW.unpriced),doc)
 ON CONFLICT(attempt_id) DO UPDATE SET weight=EXCLUDED.weight,eligible=EXCLUDED.eligible,complete=EXCLUDED.complete,payload=EXCLUDED.payload;
 PERFORM olp.dirty_commitment(NEW.commitment_bucket,olp.commitment_end(s.period,NEW.commitment_bucket));
 RETURN NEW;
END $$;
