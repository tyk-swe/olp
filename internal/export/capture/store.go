package capture

const CapturableSink = `s.enabled AND s.project_id IS NULL AND s.format IN ('json','jsonl','otlp') AND s.type <> 'otlp_traces'`

const PolicyJSON = `jsonb_build_object('id',p.id,'project_id',p.project_id,'route_slug',p.route_slug,'sink',p.sink_id,
 'sample_ratio',p.sample_ratio,'include',p.include,'redact',p.redact,'key_ids',p.key_ids,'end_user_digests',p.end_user_digests,
 'max_bytes',p.max_bytes,'enabled',p.enabled,'etag',p.etag,'expires_at',p.expires_at,
 'local_retention_enabled',p.local_retention_enabled,'local_retention_ttl_seconds',p.local_retention_ttl_seconds,
 'allow_client_opt_out',p.allow_client_opt_out,
 'redactor_revisions',COALESCE((SELECT jsonb_agg(jsonb_build_object('name',b.name,'guardrail_id',v.guardrail_id,'revision_id',v.id,'revision',v.revision,'type',g.type) ORDER BY b.position)
 FROM olp.capture_redactors b JOIN olp.guardrail_revisions v ON v.id=b.revision_id JOIN olp.guardrails g ON g.id=v.guardrail_id WHERE b.policy_id=p.id),'[]'::jsonb))`

const (
	pinRedactorsSQL = `SELECT n.pos,n.name,$1::text,g.id::text,v.id::text,v.revision,g.type,v.configuration,v.timeout_ms,v.on_error
 FROM unnest($2::text[]) WITH ORDINALITY n(name,pos)
 JOIN olp.guardrails g ON g.project_id=$1::uuid AND lower(g.name)=lower(n.name) AND g.retired_at IS NULL
 JOIN olp.guardrail_revisions v ON v.id=g.active_revision_id AND v.guardrail_id=g.id
 JOIN olp.guardrail_revision_activations a ON a.revision_id=v.id
 ORDER BY n.pos FOR SHARE OF g`
	clearPinsSQL  = `DELETE FROM olp.capture_redactors WHERE policy_id=$1`
	insertPinsSQL = `INSERT INTO olp.capture_redactors(policy_id,position,name,revision_id)
 SELECT $1,n.pos-1,n.name,n.revision FROM unnest($2::text[],$3::uuid[]) WITH ORDINALITY n(name,revision,pos)`
	loadPoliciesSQL = `SELECT ` + PolicyJSON + `,COALESCE(p.project_id,(SELECT project_id FROM olp.routes WHERE slug=p.route_slug))::text
 FROM olp.capture_policies p JOIN olp.export_sinks s ON s.id=p.sink_id
 WHERE p.enabled AND ` + CapturableSink + ` AND EXISTS(SELECT 1 FROM olp.capture_configuration WHERE singleton AND enabled)
 ORDER BY p.route_slug IS NULL,p.id LIMIT 1000`
	loadDefinitionsSQL = `SELECT DISTINCT v.id::text,g.id::text,COALESCE(g.project_id::text,''),g.type,v.configuration,v.timeout_ms,v.on_error
 FROM olp.capture_redactors b JOIN olp.guardrail_revisions v ON v.id=b.revision_id JOIN olp.guardrails g ON g.id=v.guardrail_id
 WHERE b.policy_id IN (SELECT p.id FROM olp.capture_policies p JOIN olp.export_sinks s ON s.id=p.sink_id WHERE p.enabled AND ` + CapturableSink + `)`
	routeSinkSQL = `SELECT s.id::text,s.type,s.format,s.destination,s.settings,s.credential_id::text,p.local_retention_enabled,p.local_retention_ttl_seconds FROM olp.capture_policies p
 JOIN olp.export_sinks s ON s.id=p.sink_id WHERE p.id=$1 AND p.etag=$2 AND p.enabled AND ` + CapturableSink + `
 AND EXISTS(SELECT 1 FROM olp.capture_configuration WHERE singleton AND enabled) FOR SHARE OF p,s`
	upsertLocalPayloadSQL = `INSERT INTO olp.request_captured_payloads(request_id,policy_id,input,output,tool_calls,byte_size,captured_at,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT (request_id) DO UPDATE SET
  policy_id = EXCLUDED.policy_id,
  input = EXCLUDED.input,
  output = EXCLUDED.output,
  tool_calls = EXCLUDED.tool_calls,
  byte_size = EXCLUDED.byte_size,
  captured_at = EXCLUDED.captured_at,
  expires_at = EXCLUDED.expires_at`
	purgeExpiredLocalPayloadsSQL = `WITH expired AS (
  SELECT request_id FROM olp.request_captured_payloads WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED
 )
 DELETE FROM olp.request_captured_payloads p USING expired WHERE p.request_id = expired.request_id`
)
