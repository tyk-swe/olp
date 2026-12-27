package audit

const insertSQL = `INSERT INTO olp.audit(id,actor_user_id,actor_management_token_id,action,resource_type,resource_id,outcome,source_ip,user_agent_family,project_id,before_value,after_value)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`

const insertBatchSQL = `INSERT INTO olp.audit(id,actor_user_id,actor_management_token_id,action,resource_type,resource_id,outcome,source_ip,user_agent_family,project_id,before_value,after_value)
 SELECT id,actor_user_id,actor_management_token_id,action,resource_type,resource_id,outcome,source_ip,user_agent_family,project_id,before_value,after_value
 FROM unnest($1::uuid[],$2::uuid[],$3::uuid[],$4::text[],$5::text[],$6::text[],$7::text[],$8::text[],$9::text[],$10::uuid[],$11::jsonb[],$12::jsonb[])
  AS batch(id,actor_user_id,actor_management_token_id,action,resource_type,resource_id,outcome,source_ip,user_agent_family,project_id,before_value,after_value)`

const purgeSQL = `WITH expired AS (
      SELECT ctid FROM olp.audit WHERE occurred_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.audit entry USING expired WHERE entry.ctid = expired.ctid`
