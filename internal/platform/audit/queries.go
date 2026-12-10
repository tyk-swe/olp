package audit

const insertSQL = `INSERT INTO olp.audit(id,actor_user_id,actor_management_token_id,action,resource_type,resource_id,outcome,source_ip,user_agent_family,project_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`

const purgeSQL = `WITH expired AS (
      SELECT ctid FROM olp.audit WHERE occurred_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.audit entry USING expired WHERE entry.ctid = expired.ctid`
