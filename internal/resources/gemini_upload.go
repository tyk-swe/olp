package resources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func (s *GeminiStore) PutGeminiUploadSession(ctx context.Context, contracts *ContractStore, resource *Resource, uploadURL string) (*Resource, error) {
	now := time.Now()
	if !contracts.Encrypted() || resource == nil || resource.Kind != KindGeminiUpload ||
		resource.UUID == uuid.Nil || resource.ExpiresAt == nil || !resource.ExpiresAt.After(now) ||
		resource.ExpiresAt.After(now.Add(time.Hour)) || uploadURL == "" {
		return nil, ErrContract
	}
	return database.WithTxValue(ctx, s.pool, func(tx pgx.Tx) (*Resource, error) {
		out, err := putResource(ctx, tx, resource)
		if err != nil {
			return nil, err
		}
		if err := contracts.keys.Store(ctx, tx, contracts.installation, out.UUID.String(), secrets.ProviderUploadSession, []byte(uploadURL), out.ExpiresAt); err != nil {
			return nil, err
		}
		return out, nil
	})
}

func (s *GeminiStore) ReadGeminiUploadURL(ctx context.Context, contracts *ContractStore, id uuid.UUID) (string, error) {
	if !contracts.Encrypted() || id == uuid.Nil {
		return "", ErrContract
	}
	plain, err := contracts.keys.Read(ctx, s.pool, contracts.installation, id.String(), secrets.ProviderUploadSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("Gemini upload session secret: %w", err)
	}
	return string(plain), nil
}

// ClaimGeminiUploadChunk reserves the chunk at offset for lease. It returns
// ErrTransition when the session has moved past offset, is no longer active or
// another claim is still running.
func (s *GeminiStore) ClaimGeminiUploadChunk(ctx context.Context, sessionID uuid.UUID, offset int64, lease time.Duration) error {
	tag, err := s.pool.Exec(ctx, `UPDATE olp.provider_resources
		SET metadata=metadata||jsonb_build_object('chunk_claimed_until',now()+make_interval(secs=>$3)),updated_at=now()
		WHERE id=$1 AND kind=$4 AND state='active' AND (expires_at IS NULL OR expires_at>now())
		AND (metadata->>'offset')::bigint=$2 AND ((metadata->>'chunk_claimed_until')::timestamptz>now()) IS NOT TRUE`,
		sessionID, offset, lease.Seconds(), KindGeminiUpload)
	if err != nil {
		return fmt.Errorf("claim Gemini upload chunk: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTransition
	}
	return nil
}

// EndGeminiUploadChunk stores the session's offset and drops its chunk claim.
func (s *GeminiStore) EndGeminiUploadChunk(ctx context.Context, sessionID uuid.UUID, offset int64) error {
	tag, err := s.pool.Exec(ctx, `UPDATE olp.provider_resources
		SET metadata=(metadata-'chunk_claimed_until')||jsonb_build_object('offset',$2::bigint),updated_at=now()
		WHERE id=$1 AND kind=$3 AND state='active' AND (expires_at IS NULL OR expires_at>now())`,
		sessionID, offset, KindGeminiUpload)
	if err != nil {
		return fmt.Errorf("end Gemini upload chunk: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func lockActiveGeminiUploadRow(ctx context.Context, tx pgx.Tx, owner string, sessionID uuid.UUID) ([]byte, error) {
	var state string
	var metadata []byte
	err := tx.QueryRow(ctx, `SELECT state,metadata FROM olp.provider_resources
		WHERE id=$1 AND kind=$2 AND api_key_id=$3 AND state<>$4 AND (expires_at IS NULL OR expires_at>now()) FOR UPDATE`,
		sessionID, KindGeminiUpload, owner, StateDeleted).Scan(&state, &metadata)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if state != "active" {
		return nil, ErrTransition
	}
	return metadata, nil
}

func lockActiveGeminiUpload(ctx context.Context, tx pgx.Tx, owner string, sessionID uuid.UUID, finalOffset int64) error {
	metadata, err := lockActiveGeminiUploadRow(ctx, tx, owner, sessionID)
	if err != nil {
		return err
	}
	var upload struct {
		Expected int64 `json:"expected_length"`
	}
	if json.Unmarshal(metadata, &upload) != nil || upload.Expected <= 0 || finalOffset != upload.Expected {
		return ErrContract
	}
	return nil
}

func closeGeminiUploadTx(ctx context.Context, tx pgx.Tx, owner string, sessionID uuid.UUID, offsetMeta []byte) error {
	tag, err := tx.Exec(ctx, `UPDATE olp.provider_resources SET state=$2,metadata=metadata||$3::jsonb,updated_at=now()
		WHERE id=$1 AND kind=$4 AND api_key_id=$5 AND state=$6`,
		sessionID, StateDeleted, offsetMeta, KindGeminiUpload, owner, "active")
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrTransition
	}
	return secrets.Delete(ctx, tx, secrets.ProviderUploadSession, sessionID.String())
}

func (s *GeminiStore) CancelGeminiUpload(ctx context.Context, contracts *ContractStore, owner string, sessionID uuid.UUID) error {
	if !contracts.Encrypted() || sessionID == uuid.Nil || owner == "" {
		return ErrContract
	}
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockActiveGeminiUploadRow(ctx, tx, owner, sessionID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE olp.provider_resources SET state=$2,updated_at=now()
			WHERE id=$1 AND kind=$3 AND api_key_id=$4 AND state=$5`,
			sessionID, "cancelled", KindGeminiUpload, owner, "active")
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrTransition
		}
		return secrets.Delete(ctx, tx, secrets.ProviderUploadSession, sessionID.String())
	})
}

func (s *GeminiStore) FinalizeGeminiUpload(ctx context.Context, contracts *ContractStore, owner string, sessionID uuid.UUID, finalOffset int64, file *Resource) (*Resource, error) {
	if !contracts.Encrypted() || sessionID == uuid.Nil || file == nil || file.Kind != KindGeminiFile || file.APIKeyID != owner {
		return nil, ErrContract
	}
	offsetMeta, err := json.Marshal(struct {
		Offset int64 `json:"offset"`
	}{Offset: finalOffset})
	if err != nil {
		return nil, err
	}
	return database.WithTxValue(ctx, s.pool, func(tx pgx.Tx) (*Resource, error) {
		if err := lockActiveGeminiUpload(ctx, tx, owner, sessionID, finalOffset); err != nil {
			return nil, err
		}
		created, err := putResource(ctx, tx, file)
		if err != nil {
			return nil, err
		}
		if err := closeGeminiUploadTx(ctx, tx, owner, sessionID, offsetMeta); err != nil {
			return nil, err
		}
		return created, nil
	})
}
