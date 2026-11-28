package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/plugin/abi"
)

const selectPlugin = `SELECT p.digest, p.abi_version, p.size_bytes, p.executable, p.manifest, p.etag::text,
	p.installed_by::text, i.email, p.installed_at, p.approved_by::text, a.email, p.approved_at
	FROM olp.plugins p JOIN olp.users i ON i.id = p.installed_by LEFT JOIN olp.users a ON a.id = p.approved_by`

func loadPlugin(ctx context.Context, q database.Queryer, digest string) (contract.Plugin, error) {
	return scanPlugin(q.QueryRow(ctx, selectPlugin+" WHERE p.digest=$1", digest))
}

func scanPlugin(row pgx.Row) (contract.Plugin, error) {
	var p contract.Plugin
	var manifest []byte
	var etag, installedBy string
	var executable, approvedBy, approvedByEmail *string
	var approvedAt *time.Time
	err := row.Scan(&p.Digest, &p.AbiVersion, &p.SizeBytes, &executable, &manifest, &etag, &installedBy, &p.InstalledByEmail, &p.InstalledAt, &approvedBy, &approvedByEmail, &approvedAt)
	if err != nil {
		return p, err
	}
	p.Executable = nullable.NewNullNullable[string]()
	if executable != nil {
		p.Executable.Set(*executable)
	}
	p.Etag, p.InstalledBy = uuid.MustParse(etag), uuid.MustParse(installedBy)
	p.ApprovedBy, p.ApprovedByEmail, p.ApprovedAt = nullable.NewNullNullable[uuid.UUID](), nullable.NewNullNullable[string](), nullable.NewNullNullable[time.Time]()
	if approvedAt != nil {
		p.ApprovedBy.Set(uuid.MustParse(*approvedBy))
		p.ApprovedByEmail.Set(*approvedByEmail)
		p.ApprovedAt.Set(*approvedAt)
	}
	return p, json.Unmarshal(manifest, &p.Manifest)
}

func listPlugins(ctx context.Context, q database.Queryer, includeUnconfined bool) ([]contract.Plugin, error) {
	rows, err := q.Query(ctx, selectPlugin+" WHERE $1 OR p.executable IS NULL ORDER BY p.manifest->>'name', p.installed_at DESC, p.digest", includeUnconfined)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (contract.Plugin, error) { return scanPlugin(row) })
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

func isPermitted(ctx context.Context, q database.Queryer, digest string) (bool, error) {
	var exists bool
	err := q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.plugins WHERE digest=$1 AND executable IS NOT NULL)", digest).Scan(&exists)
	return exists, err
}

func countPlugins(ctx context.Context, q database.Queryer) (int, error) {
	var count int
	err := q.QueryRow(ctx, "SELECT count(*) FROM olp.plugins").Scan(&count)
	return count, err
}

func countPluginsWithDigest(ctx context.Context, q database.Queryer, digest string) (matching, total int, err error) {
	err = q.QueryRow(ctx, "SELECT count(*) FILTER (WHERE digest=$1), count(*) FROM olp.plugins", digest).Scan(&matching, &total)
	return matching, total, err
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

func insertExecutable(ctx context.Context, tx pgx.Tx, file ExecutableFile, manifest []byte, owner string) error {
	_, err := tx.Exec(ctx, "INSERT INTO olp.plugins(digest,abi_version,manifest,executable,size_bytes,etag,installed_by,approved_by,approved_at) VALUES($1,$2,$3,$4,$5,$6,$7,$7,now())",
		file.Digest, abi.Version, manifest, file.Name, file.Size, ids.New(), owner)
	return err
}

func markApproved(ctx context.Context, tx pgx.Tx, digest, owner string) error {
	_, err := tx.Exec(ctx, "UPDATE olp.plugins SET approved_by=$1, approved_at=now(), etag=$2 WHERE digest=$3", owner, ids.New(), digest)
	return err
}

func deletePlugin(ctx context.Context, tx pgx.Tx, digest string) error {
	_, err := tx.Exec(ctx, "DELETE FROM olp.plugins WHERE digest=$1", digest)
	return err
}

// retireGrants retires, as a plugin build is uninstalled, the unrevoked
// grants its grant enrollment created that have not lapsed, and returns their
// credential versions. No draft or revision pins the build any more, and a
// grant serves only a provider pinning the build that enrolled it, so nothing
// can use them: like a worker retiring a grant no configuration uses (see
// package grants), this deletes their refresh tokens and lapses them, without
// notifying anyone, since nothing served them. A restored revision, or a
// reinstalled build, serves their credential versions only after a new grant
// enrollment.
func retireGrants(ctx context.Context, tx pgx.Tx, digest string) ([]string, error) {
	var retired, refreshTokens []string
	err := tx.QueryRow(ctx, `WITH retired AS (
		UPDATE olp.provider_grants g SET lapsed_at=now(),refresh_token_id=NULL,refresh_at=NULL,refresh_attempt_id=NULL,updated_at=now()
		FROM olp.provider_credentials c WHERE c.id=g.credential_id AND c.plugin_digest=$1 AND c.revoked_at IS NULL AND g.lapsed_at IS NULL
		RETURNING g.credential_id::text credential_id, old.refresh_token_id::text refresh_token_id
		) SELECT array_agg(credential_id), array_remove(array_agg(refresh_token_id), NULL) FROM retired`, digest).Scan(&retired, &refreshTokens)
	if err != nil || len(refreshTokens) == 0 {
		return retired, err
	}
	return retired, secrets.Delete(ctx, tx, secrets.ProviderGrantRefresh, refreshTokens...)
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
