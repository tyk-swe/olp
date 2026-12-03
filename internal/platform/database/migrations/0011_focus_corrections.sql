CREATE FUNCTION olp.has_metadata_gap(window_start timestamptz, window_end timestamptz)
RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT EXISTS (SELECT 1 FROM olp.request_metadata_ingestion_gaps
                 WHERE last_observed_at >= window_start AND first_observed_at < window_end)
     OR EXISTS (SELECT 1 FROM olp.request_metadata_gap_hourly
                 WHERE last_observed_at >= window_start AND first_observed_at < window_end)
$$;

CREATE FUNCTION olp.dirty_disabled_focus_day() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE affected date := (NEW.observed_at AT TIME ZONE 'UTC')::date;
BEGIN
 IF EXISTS (SELECT 1 FROM olp.export_sinks WHERE enabled AND 'focus'=ANY(streams)) THEN
  RETURN NEW;
 END IF;
 INSERT INTO olp.focus_dirty_days(day,version)
 SELECT affected,nextval('olp.focus_dirty_version')
 WHERE EXISTS (SELECT 1 FROM olp.export_sinks s JOIN olp.focus_datasets d ON d.sink_id=s.id
               WHERE 'focus'=ANY(s.streams) AND d.charge_date=affected)
 ON CONFLICT(day) DO UPDATE SET version=EXCLUDED.version;
 RETURN NEW;
END $$;

CREATE TRIGGER dirty_disabled_focus_day AFTER INSERT ON olp.attempt_usage_facts
 FOR EACH ROW EXECUTE FUNCTION olp.dirty_disabled_focus_day();

CREATE FUNCTION olp.dirty_focus_gap() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 WITH affected_periods AS (
  SELECT id,bucket_start,bucket_end FROM olp.commitment_periods
  WHERE bucket_end>NEW.first_observed_at AND bucket_start<=NEW.last_observed_at
 ), days AS (
  SELECT DISTINCT d.charge_date FROM olp.focus_datasets d
  WHERE d.charge_date BETWEEN (NEW.first_observed_at AT TIME ZONE 'UTC')::date
                          AND (NEW.last_observed_at AT TIME ZONE 'UTC')::date
   OR EXISTS (SELECT 1 FROM affected_periods p
              WHERE d.charge_date+1>p.bucket_start AND d.charge_date<p.bucket_end)
   OR EXISTS (SELECT 1 FROM affected_periods p JOIN olp.commitment_usage u ON u.period_id=p.id
              WHERE u.observed_at>=d.charge_date AND u.observed_at<d.charge_date+1)
 )
 INSERT INTO olp.focus_dirty_days(day,version)
 SELECT charge_date,nextval('olp.focus_dirty_version') FROM days ORDER BY charge_date
 ON CONFLICT(day) DO UPDATE SET version=EXCLUDED.version;
 RETURN NEW;
END $$;

CREATE TRIGGER dirty_focus_gap AFTER INSERT ON olp.request_metadata_ingestion_gaps
 FOR EACH ROW EXECUTE FUNCTION olp.dirty_focus_gap();

UPDATE olp.focus_datasets d
 SET dirty_version=NULL
 FROM olp.export_sinks s
 WHERE s.id=d.sink_id AND d.delivered_at IS NOT NULL
  AND d.charge_date>(now() AT TIME ZONE 'UTC')::date
      - COALESCE((SELECT value::int FROM olp.settings WHERE key='retention.usage_days'),90)
  AND NOT EXISTS (SELECT 1 FROM olp.attempt_usage_hourly h
                  WHERE h.bucket>=d.charge_date AND h.bucket<d.charge_date+1
                    AND CASE WHEN s.settings->>'cost_basis'='charge'
                             THEN h.focus_charge_detail_missing ELSE h.focus_cost_detail_missing END);
