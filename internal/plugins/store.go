package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/plugin/abi"
)

type Record struct {
	Digest           string
	ABIVersion       int32
	SizeBytes        int64
	RawManifest      json.RawMessage
	Manifest         abi.Manifest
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

func loadPlugin(ctx context.Context, q database.Queryer, digest string) (Record, error) {
	return scanPlugin(q.QueryRow(ctx, selectPlugin+" WHERE p.digest=$1", digest))
}

func scanPlugin(row pgx.Row) (Record, error) {
	var r Record
	var manifest []byte
	err := row.Scan(&r.Digest, &r.ABIVersion, &r.SizeBytes, &manifest, &r.ETag, &r.InstalledBy, &r.InstalledByEmail, &r.InstalledAt, &r.ApprovedBy, &r.ApprovedByEmail, &r.ApprovedAt)
	if err != nil {
		return r, err
	}
	r.RawManifest = manifest
	return r, json.Unmarshal(manifest, &r.Manifest)
}

func listPlugins(ctx context.Context, q database.Queryer) ([]Record, error) {
	rows, err := q.Query(ctx, selectPlugin+" ORDER BY p.manifest->>'name', p.installed_at DESC, p.digest")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Record, error) { return scanPlugin(row) })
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

func countPlugins(ctx context.Context, q database.Queryer) (int, error) {
	var count int
	err := q.QueryRow(ctx, "SELECT count(*) FROM olp.plugins").Scan(&count)
	return count, err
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

func pinnedDigests(ctx context.Context, q database.Queryer, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT pl.digest FROM olp.plugins pl
		WHERE pl.approved_at IS NOT NULL AND (
			EXISTS (
				SELECT 1 FROM olp.providers p LEFT JOIN olp.provider_revisions r ON r.id=p.active_revision_id
				WHERE p.kind='plugin' AND p.configuration->>'profile_revision'=pl.digest
				   OR r.configuration->>'kind'='plugin' AND r.configuration->>'profile_revision'=pl.digest
			)
			OR EXISTS (
				SELECT 1 FROM olp.guardrails g JOIN olp.guardrail_revisions r ON r.id=g.active_revision_id
				WHERE g.type='plugin' AND r.configuration->>'plugin_version'=pl.digest
			)
			OR EXISTS (
				SELECT 1 FROM olp.route_revisions r, jsonb_array_elements(r.behavior->'selectors') s
				WHERE s #>> '{when,plugin,digest}'=pl.digest
			)
		)
		ORDER BY pl.approved_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func pinningResources(ctx context.Context, q database.Queryer, digest string) (string, error) {
	rows, err := q.Query(ctx, `SELECT name FROM (SELECT p.name, p.id FROM olp.providers p
		WHERE p.kind='plugin' AND p.configuration->>'profile_revision'=$1
		   OR EXISTS (SELECT 1 FROM olp.provider_revisions r WHERE r.provider_id=p.id AND r.configuration->>'kind'='plugin' AND r.configuration->>'profile_revision'=$1)
		   OR EXISTS (SELECT 1 FROM olp.code_route_revisions r WHERE r.connections->p.id::text->>'kind'='plugin' AND r.connections->p.id::text->>'profile_revision'=$1)
		UNION SELECT g.name, g.id FROM olp.guardrails g
		JOIN olp.guardrail_revisions r ON r.guardrail_id=g.id
		WHERE g.type='plugin' AND r.configuration->>'plugin_version'=$1
		UNION SELECT d.slug, d.id FROM olp.route_drafts d
		WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(d.behavior->'selectors') selector WHERE selector #>> '{when,plugin,digest}'=$1)
		UNION SELECT r.slug, r.id FROM olp.route_revisions r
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

type GuardrailBuild struct {
	Name      string
	Approved  bool
	Guardrail bool
}

func FindGuardrailBuild(ctx context.Context, q database.Queryer, digest string) (*GuardrailBuild, error) {
	var b GuardrailBuild
	err := q.QueryRow(ctx, "SELECT manifest->>'name', approved_at IS NOT NULL, COALESCE((manifest->'capabilities'->>'guardrail')::boolean, false) FROM olp.plugins WHERE digest=$1", digest).
		Scan(&b.Name, &b.Approved, &b.Guardrail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}
