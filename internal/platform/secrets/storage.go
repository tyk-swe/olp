package secrets

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/platform/audit"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
)

type Credential interface{ credential() }

type Sealed struct{ Secret string }

type External struct{ Reference store.Reference }

func (Sealed) credential()   {}
func (External) credential() {}

func (Sealed) String() string { return "Sealed([REDACTED])" }

var errUnknownPurpose = errors.New("an encrypted secret names an unknown purpose")

// VerifyAll authenticates every stored secret, including expired records and
// old key versions, and counts the records under each key version. A version
// number alone does not identify key material, so a process refuses a ring
// that cannot open everything the installation stores.
func (k *KeyRing) VerifyAll(ctx context.Context, q database.Queryer, installation string) (map[int]int, error) {
	rows, err := q.Query(ctx, "SELECT id::text,purpose,key_version,ciphertext FROM olp.secrets ORDER BY id")
	if err != nil {
		// The database error names the failure, such as a missing grant, and
		// carries no record material.
		return nil, fmt.Errorf("cannot inspect encrypted records: %w", err)
	}
	defer rows.Close()
	versions := map[int]int{}
	for rows.Next() {
		var id, name string
		var version int
		var ciphertext []byte
		if err = rows.Scan(&id, &name, &version, &ciphertext); err != nil {
			return nil, errors.New("cannot read encrypted record")
		}
		purpose, ok := ParseSealPurpose(name)
		if !ok {
			return nil, errUnknownPurpose
		}
		if !k.Has(version) {
			return nil, errors.New("master key ring is missing a stored version")
		}
		if _, err = k.Open(installation, purpose, id, version, ciphertext); err != nil {
			return nil, err
		}
		versions[version]++
	}
	if err = rows.Err(); err != nil {
		return nil, errors.New("cannot inspect encrypted records")
	}
	return versions, nil
}

func (k *KeyRing) Store(ctx context.Context, tx pgx.Tx, installation, id string, purpose SealPurpose, data []byte, expires *time.Time) error {
	var active int
	if err := tx.QueryRow(ctx, "SELECT active_key_version FROM olp.installation WHERE singleton FOR KEY SHARE").Scan(&active); err != nil {
		return err
	}
	if active != k.Active {
		return errors.New("reload the active master key before writing secrets")
	}
	ciphertext, err := k.Seal(installation, purpose, id, data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO olp.secrets(id,purpose,key_version,ciphertext,expires_at) VALUES($1,$2,$3,$4,$5)
        ON CONFLICT(id) DO UPDATE SET key_version=excluded.key_version,ciphertext=excluded.ciphertext,expires_at=excluded.expires_at`, id, purpose, k.Active, ciphertext, expires)
	return err
}

func ClearExpiry(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "UPDATE olp.secrets SET expires_at=NULL WHERE id=$1", id)
	return err
}

func Delete(ctx context.Context, tx pgx.Tx, purpose SealPurpose, secretIDs ...string) error {
	_, err := tx.Exec(ctx, "DELETE FROM olp.secrets WHERE id=ANY($1::uuid[]) AND purpose=$2", secretIDs, purpose)
	return err
}

func DeleteUnretainedContinuation(ctx context.Context, tx pgx.Tx, resourceID uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM olp.secrets WHERE id=$1 AND purpose=$2
		AND NOT EXISTS(SELECT 1 FROM olp.provider_resources WHERE id=$1)`, resourceID, ProviderContinuation)
	return err
}

func DeleteByID(ctx context.Context, tx pgx.Tx, secretIDs ...string) (int64, error) {
	tag, err := tx.Exec(ctx, "DELETE FROM olp.secrets WHERE id=ANY($1::uuid[])", secretIDs)
	return tag.RowsAffected(), err
}

func DeletePurpose(ctx context.Context, tx pgx.Tx, purpose SealPurpose) error {
	_, err := tx.Exec(ctx, "DELETE FROM olp.secrets WHERE purpose=$1", purpose)
	return err
}

func DeleteExpired(ctx context.Context, tx pgx.Tx, limit int) error {
	_, err := tx.Exec(ctx, `WITH expired AS (
      SELECT ctid FROM olp.secrets WHERE expires_at <= now() LIMIT $1 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.secrets target USING expired WHERE target.ctid = expired.ctid`, limit)
	return err
}

func PurgeExpired(ctx context.Context, tx pgx.Tx, before time.Time, limit int) (int64, error) {
	tag, err := tx.Exec(ctx, `WITH expired AS (
      SELECT ctid FROM olp.secrets WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.secrets target USING expired WHERE target.ctid = expired.ctid`, before, limit)
	return tag.RowsAffected(), err
}

func (k *KeyRing) Read(ctx context.Context, query database.Queryer, installation, id string, purpose SealPurpose) ([]byte, error) {
	var version int
	var encrypted []byte
	err := query.QueryRow(ctx, "SELECT key_version,ciphertext FROM olp.secrets WHERE id=$1 AND purpose=$2 AND (expires_at IS NULL OR expires_at>now())", id, purpose).Scan(&version, &encrypted)
	if err != nil {
		return nil, err
	}
	return k.Open(installation, purpose, id, version, encrypted)
}

func (k *KeyRing) ReadBatch(ctx context.Context, query database.Queryer, installation string, ids []string, purpose SealPurpose) (map[string][]byte, error) {
	out := make(map[string][]byte, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return out, nil
	}
	rows, err := query.Query(ctx, "SELECT id::text,key_version,ciphertext FROM olp.secrets WHERE id=ANY($1::uuid[]) AND purpose=$2 AND (expires_at IS NULL OR expires_at>now())", unique, purpose)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var version int
		var encrypted []byte
		if err := rows.Scan(&id, &version, &encrypted); err != nil {
			return nil, err
		}
		plain, err := k.Open(installation, purpose, id, version, encrypted)
		if err != nil {
			return nil, err
		}
		out[id] = plain
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Rotate commits one batch at a time. An interrupted run can resume with the
// same ring; old keys are removable only when Status reports no remaining rows.
func (k *KeyRing) Rotate(ctx context.Context, pool *pgxpool.Pool, installation string) (int, error) {
	total := 0
	for {
		n, err := k.rotateBatch(ctx, pool, installation, total == 0)
		total += n
		if err != nil || n == 0 {
			return total, err
		}
	}
}
func (k *KeyRing) rotateBatch(ctx context.Context, pool *pgxpool.Pool, installation string, validateDestination bool) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := database.Acquire(ctx, tx, database.InstallationScope(database.Exclusive)); err != nil {
		return 0, err
	}
	var active int
	if err = tx.QueryRow(ctx, "SELECT active_key_version FROM olp.installation WHERE singleton FOR UPDATE").Scan(&active); err != nil {
		return 0, err
	}
	if k.Active < active || !k.Has(active) {
		return 0, errors.New("rotation requires the current key and a nondecreasing active version")
	}
	if validateDestination {
		// Before the first write of each run, authenticate every record that
		// batches will skip, including expired records. A resumed version must
		// use the same key material as the batches already committed.
		rows, err := tx.Query(ctx, "SELECT id::text,purpose,ciphertext FROM olp.secrets WHERE key_version=$1", k.Active)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, name string
			var ciphertext []byte
			if err = rows.Scan(&id, &name, &ciphertext); err != nil {
				return 0, err
			}
			purpose, ok := ParseSealPurpose(name)
			if !ok {
				return 0, errUnknownPurpose
			}
			if _, err = k.Open(installation, purpose, id, k.Active, ciphertext); err != nil {
				return 0, err
			}
		}
		if err = rows.Err(); err != nil {
			return 0, err
		}
		rows.Close()
	}
	rows, err := tx.Query(ctx, "SELECT id::text,purpose,key_version,ciphertext FROM olp.secrets WHERE key_version<>$1 ORDER BY id LIMIT 100 FOR UPDATE", k.Active)
	if err != nil {
		return 0, err
	}
	type record struct {
		id      string
		purpose SealPurpose
		version int
		data    []byte
	}
	var records []record
	for rows.Next() {
		var r record
		var name string
		if err = rows.Scan(&r.id, &name, &r.version, &r.data); err != nil {
			rows.Close()
			return 0, err
		}
		var ok bool
		if r.purpose, ok = ParseSealPurpose(name); !ok {
			rows.Close()
			return 0, errUnknownPurpose
		}
		records = append(records, r)
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()
	for _, r := range records {
		plain, err := k.Open(installation, r.purpose, r.id, r.version, r.data)
		if err != nil {
			return 0, err
		}
		encrypted, err := k.Seal(installation, r.purpose, r.id, plain)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, "UPDATE olp.secrets SET key_version=$1,ciphertext=$2 WHERE id=$3", k.Active, encrypted, r.id); err != nil {
			return 0, err
		}
	}
	if _, err = tx.Exec(ctx, "UPDATE olp.installation SET active_key_version=$1 WHERE singleton", k.Active); err != nil {
		return 0, err
	}
	if active != k.Active {
		if err = audit.Insert(ctx, tx, audit.Entry{Action: "master_key.rotate", ResourceType: "installation", ResourceID: installation, Outcome: "success", UserAgentFamily: "olp-cli"}); err != nil {
			return 0, err
		}
	}
	return len(records), tx.Commit(ctx)
}
