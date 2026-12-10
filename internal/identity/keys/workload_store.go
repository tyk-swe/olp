package keys

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type StoredWorkloadIssuer struct {
	ID     string
	Config workload.Config
	ETag   string
}

const selectWorkloadIssuer = "SELECT id::text,document,etag::text FROM olp.workload_issuers WHERE issuer=$1"

func ReadWorkloadIssuerDocuments(ctx context.Context, q database.Queryer) ([]workload.Config, error) {
	rows, err := q.Query(ctx, "SELECT document FROM olp.workload_issuers ORDER BY issuer")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[workload.Config])
}

func FindWorkloadIssuer(ctx context.Context, q database.Queryer, issuer string) (StoredWorkloadIssuer, bool, error) {
	return scanWorkloadIssuer(q.QueryRow(ctx, selectWorkloadIssuer, issuer))
}

func LockWorkloadIssuer(ctx context.Context, tx pgx.Tx, issuer string) (StoredWorkloadIssuer, bool, error) {
	return scanWorkloadIssuer(tx.QueryRow(ctx, selectWorkloadIssuer+" FOR UPDATE", issuer))
}

func scanWorkloadIssuer(row pgx.Row) (StoredWorkloadIssuer, bool, error) {
	var stored StoredWorkloadIssuer
	err := row.Scan(&stored.ID, &stored.Config, &stored.ETag)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredWorkloadIssuer{}, false, nil
	}
	return stored, err == nil, err
}

var workloadKeyNamespace = uuid.MustParse("f6f67f12-d053-5d5a-8073-0b0b95eb61ce")

type WorkloadSubject struct {
	IssuerID, CreatedBy, Digest string
	Mapping                     workload.Mapping
}

func EnrollWorkloadKey(ctx context.Context, tx pgx.Tx, subject WorkloadSubject) error {
	id := uuid.NewSHA1(workloadKeyNamespace, []byte(subject.Digest)).String()
	lookup := "wi_" + subject.Digest[:32]
	policy, err := json.Marshal(authority.WorkloadPolicy(subject.Mapping))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id,workload_issuer_id,workload_digest,workload_mapping)
 VALUES($1,$2,$3,$4,$5,$6,$1,$7,$8,$9,$10) ON CONFLICT(workload_digest) WHERE workload_digest IS NOT NULL DO NOTHING`, id, lookup, make([]byte, 32), "Workload "+subject.Digest[:12], subject.CreatedBy, policy, subject.Mapping.ProjectID, subject.IssuerID, subject.Digest, subject.Mapping.Name)
	return err
}
