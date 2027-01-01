package admin

import "github.com/tyk-swe/olp/internal/export/capture"

const (
	sinkOptionsSQL         = `SELECT s.id::text,s.name,s.type FROM olp.export_sinks s WHERE ` + capture.CapturableSink + ` ORDER BY s.id LIMIT 1001`
	configurationSQL       = `SELECT enabled,etag::text FROM olp.capture_configuration WHERE singleton`
	lockConfigurationSQL   = configurationSQL + ` FOR UPDATE`
	updateConfigurationSQL = `UPDATE olp.capture_configuration SET enabled=$1,etag=$2,updated_by=$3,updated_at=now() WHERE singleton`
	listPoliciesSQL        = `SELECT ` + capture.PolicyJSON + ` FROM olp.capture_policies p
 WHERE p.id<$1::uuid AND ($2 OR p.project_id=ANY($3::uuid[])) ORDER BY p.id DESC LIMIT $4`
	getPolicySQL    = `SELECT ` + capture.PolicyJSON + ` FROM olp.capture_policies p WHERE p.id=$1`
	lockPolicySQL   = getPolicySQL + ` FOR UPDATE`
	createPolicySQL = `INSERT INTO olp.capture_policies(id,project_id,route_slug,sink_id,sample_ratio,include,redact,max_bytes,enabled,etag,created_by,key_ids,end_user_digests,expires_at,local_retention_enabled,local_retention_ttl_seconds,allow_client_opt_out)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`
	updatePolicySQL  = `UPDATE olp.capture_policies SET sink_id=$2,sample_ratio=$3,include=$4,redact=$5,max_bytes=$6,enabled=$7,etag=$8,key_ids=$9,end_user_digests=$10,expires_at=$11,local_retention_enabled=$12,local_retention_ttl_seconds=$13,allow_client_opt_out=$14,updated_at=now() WHERE id=$1`
	deletePolicySQL  = `DELETE FROM olp.capture_policies WHERE id=$1`
	countPoliciesSQL = `SELECT count(*) FROM olp.capture_policies`
	sinkScopeSQL     = `SELECT s.project_id IS NULL AND s.enabled,` + capture.CapturableSink + ` FROM olp.export_sinks s WHERE s.id=$1 FOR SHARE`
	keyProjectsSQL   = `SELECT id::text,project_id::text FROM olp.api_keys WHERE id=ANY($1::uuid[]) FOR SHARE`
)
