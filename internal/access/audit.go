package access

const auditResourceProjectSQL = `SELECT (CASE $1::text
 WHEN 'project' THEN (SELECT p.id FROM olp.projects p WHERE p.id=$2::uuid)
 WHEN 'api_key' THEN (SELECT k.project_id FROM olp.api_keys k WHERE k.id=$2::uuid)
 WHEN 'budget_group' THEN (SELECT g.project_id FROM olp.budget_groups g WHERE g.id=$2::uuid)
 WHEN 'provider_resource' THEN (SELECT COALESCE(k.project_id,p.project_id,rt.project_id) FROM olp.provider_resources r JOIN olp.api_keys k ON k.id=r.api_key_id JOIN olp.providers p ON p.id=r.provider_id LEFT JOIN olp.routes rt ON rt.slug=r.route_slug WHERE r.id=$2::uuid)
 WHEN 'provider' THEN (SELECT p.project_id FROM olp.providers p WHERE p.id=$2::uuid)
 WHEN 'provider_credential' THEN (SELECT p.project_id FROM olp.provider_credentials c JOIN olp.providers p ON p.id=c.provider_id WHERE c.id=$2::uuid)
 WHEN 'provider_slot' THEN (SELECT p.project_id FROM olp.provider_slots s JOIN olp.providers p ON p.id=s.provider_id WHERE s.id=$2::uuid)
 WHEN 'provider_model' THEN (SELECT p.project_id FROM olp.provider_models m JOIN olp.providers p ON p.id=m.provider_id WHERE m.id=$2::uuid)
 WHEN 'route' THEN (SELECT r.project_id FROM olp.routes r WHERE r.id=$2::uuid)
 WHEN 'route_draft' THEN (SELECT d.project_id FROM olp.route_drafts d WHERE d.id=$2::uuid)
 WHEN 'route_revision' THEN (SELECT r.project_id FROM olp.route_revisions rr JOIN olp.routes r ON r.id=rr.route_id WHERE rr.id=$2::uuid)
 WHEN 'notification_destination' THEN (SELECT d.project_id FROM olp.notification_destinations d WHERE d.id=$2::uuid)
 WHEN 'notification_rule' THEN (SELECT r.project_id FROM olp.notification_rules r WHERE r.id=$2::uuid)
 WHEN 'alert_finding' THEN (SELECT f.project_id FROM olp.alert_findings f WHERE f.id=$2::uuid)
 WHEN 'export_sink' THEN (SELECT s.project_id FROM olp.export_sinks s WHERE s.id=$2::uuid)
 WHEN 'sink' THEN (SELECT s.project_id FROM olp.managed_export_sinks s WHERE s.id=$2::uuid)
 WHEN 'mcp_server' THEN (SELECT s.project_id FROM olp.mcp_servers s WHERE s.id=$2::uuid)
 WHEN 'retrieval_binding' THEN (SELECT b.project_id FROM olp.retrieval_bindings b WHERE b.id=$2::uuid)
 WHEN 'capture_policy' THEN (SELECT p.project_id FROM olp.capture_policies p WHERE p.id=$2::uuid)
 END)::text`
