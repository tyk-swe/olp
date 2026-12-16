package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/plugin/abi"
)

type record struct {
	Digest           string
	ABIVersion       int32
	SizeBytes        int64
	Manifest         contract.PluginManifest
	ETag             string
	InstalledBy      string
	InstalledByEmail string
	InstalledAt      time.Time
	ApprovedBy       *string
	ApprovedByEmail  *string
	ApprovedAt       *time.Time
}

const selectPlugin = `SELECT p.digest, p.abi_version, p.size_bytes, p.manifest, p.etag::text,
	p.installed_by::text, i.email, p.installed_at, p.approved_by::text, a.email, p.approved_at
	FROM olp.plugins p JOIN olp.users i ON i.id = p.installed_by LEFT JOIN olp.users a ON a.id = p.approved_by`

func loadPlugin(ctx context.Context, q database.Queryer, digest string) (record, error) {
	return scanPlugin(q.QueryRow(ctx, selectPlugin+" WHERE p.digest=$1", digest))
}

func scanPlugin(row pgx.Row) (record, error) {
	var r record
	var manifest []byte
	err := row.Scan(&r.Digest, &r.ABIVersion, &r.SizeBytes, &manifest, &r.ETag, &r.InstalledBy, &r.InstalledByEmail, &r.InstalledAt, &r.ApprovedBy, &r.ApprovedByEmail, &r.ApprovedAt)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(manifest, &r.Manifest)
}

func listPlugins(ctx context.Context, q database.Queryer) ([]record, error) {
	rows, err := q.Query(ctx, selectPlugin+" ORDER BY p.manifest->>'name', p.installed_at DESC, p.digest")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) { return scanPlugin(row) })
}

func approvalsByDigest(ctx context.Context, q database.Queryer, digests []string) (map[string]bool, error) {
	rows, err := q.Query(ctx, "SELECT digest, approved_at IS NOT NULL FROM olp.plugins WHERE digest = ANY($1)", digests)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	approved := map[string]bool{}
	for rows.Next() {
		var digest string
		var isApproved bool
		if err := rows.Scan(&digest, &isApproved); err != nil {
			return nil, err
		}
		approved[digest] = isApproved
	}
	return approved, rows.Err()
}

type newModule struct {
	digest      string
	manifest    []byte
	module      []byte
	installedBy string
}

func insertModule(ctx context.Context, tx pgx.Tx, m newModule) (bool, error) {
	tag, err := tx.Exec(ctx, "INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (digest) DO NOTHING",
		m.digest, abi.Version, m.manifest, m.module, len(m.module), ids.New(), m.installedBy)
	return tag.RowsAffected() > 0, err
}

func markApproved(ctx context.Context, tx pgx.Tx, digest, owner string) error {
	_, err := tx.Exec(ctx, "UPDATE olp.plugins SET approved_by=$1, approved_at=now(), etag=$2 WHERE digest=$3", owner, ids.New(), digest)
	return err
}

func deletePlugin(ctx context.Context, tx pgx.Tx, digest string) error {
	_, err := tx.Exec(ctx, "DELETE FROM olp.plugins WHERE digest=$1", digest)
	return err
}

func pinningResources(ctx context.Context, q database.Queryer, digest string) (string, error) {
	rows, err := q.Query(ctx, `SELECT name FROM (SELECT p.name, p.id FROM olp.providers p
		WHERE p.kind='plugin' AND p.configuration->>'profile_revision'=$1
		   OR EXISTS (SELECT 1 FROM olp.provider_revisions r WHERE r.id=p.active_revision_id AND r.configuration->>'kind'='plugin' AND r.configuration->>'profile_revision'=$1)
		   OR EXISTS (SELECT 1 FROM olp.code_route_revisions r JOIN olp.code_routes c ON c.latest_revision_id=r.id WHERE r.connections->p.id::text->>'kind'='plugin' AND r.connections->p.id::text->>'profile_revision'=$1)
		UNION SELECT r.name, r.provider_id FROM olp.provider_revisions r
		JOIN olp.provider_resources x ON x.provider_revision_id=r.id AND x.provider_id=r.provider_id
		WHERE r.configuration->>'kind'='plugin' AND r.configuration->>'profile_revision'=$1
			AND ((x.state<>'deleted' AND (x.expires_at IS NULL OR x.expires_at>now()))
				OR EXISTS (SELECT 1 FROM olp.retained_settlements s WHERE s.resource_id=x.id AND s.state<>'closed'))
		UNION SELECT g.name, g.id FROM olp.guardrails g
		JOIN olp.guardrail_revisions r ON r.guardrail_id=g.id
		WHERE g.type='plugin' AND r.configuration->>'plugin_version'=$1 AND (
			r.id=g.active_revision_id OR (g.retired_at IS NULL AND r.id=g.latest_revision_id)
			OR r.id IN (SELECT (entry->>'revision_id')::uuid FROM olp.guardrail_policy_revisions v,
				jsonb_array_elements(v.entries) entry WHERE v.id IN (SELECT active_revision_id FROM olp.guardrail_policies
					UNION SELECT policy_revision_id FROM olp.guardrail_attachments
					UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments)))
		UNION SELECT d.slug, d.id FROM (SELECT DISTINCT ON (project_id,slug) slug,id,behavior FROM olp.route_drafts ORDER BY project_id,slug,updated_at DESC,id DESC) d
		WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(d.behavior->'selectors') selector WHERE selector #>> '{when,plugin,digest}'=$1)
		UNION SELECT r.slug, r.id FROM olp.route_revisions r JOIN olp.routes active ON active.latest_revision_id=r.id AND active.state='active'
		WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(r.behavior->'selectors') selector WHERE selector #>> '{when,plugin,digest}'=$1)
		) pins ORDER BY lower(name), id`, digest)
	if err != nil {
		return "", err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(names) == 0 {
		return "", err
	}
	const shown = 10
	quoted := make([]string, 0, shown)
	for _, name := range names[:min(len(names), shown)] {
		quoted = append(quoted, strconv.Quote(name))
	}
	listed := strings.Join(quoted, ", ")
	if len(names) > shown {
		listed += fmt.Sprintf(" and %d more resources", len(names)-shown)
	}
	return listed, nil
}
