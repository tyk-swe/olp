package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type StagePayload struct {
	Manifest         *protocol.Manifest         `json:"manifest,omitempty"`
	SuggestedOrigins []protocol.SuggestedOrigin `json:"suggested_origins"`
	Bundle           []byte                     `json:"bundle,omitempty"`
	ErrorDetail      string                     `json:"error_detail,omitempty"`
	Logs             string                     `json:"logs"`
}

type StageJob struct {
	StageSpec
	digest string
}

func (o *Orchestrator) PrepareStage(ctx context.Context, input protocol.StageInput, uploadedArchive []byte) (StageJob, error) {
	if o.driver == nil {
		return StageJob{}, ErrDisabled
	}
	id, secret := uuid.NewString(), Token()
	proxy, err := o.proxy("stage", secret)
	if err != nil {
		return StageJob{}, err
	}
	source, uploadURL, digest, err := o.stageSource(ctx, id, input, uploadedArchive)
	if err != nil {
		return StageJob{}, err
	}
	spec := StageSpec{
		JobID: id, Token: secret, ServerURL: o.config.ServerURL, ProxyURL: proxy, UploadURL: uploadURL,
		Input: protocol.StageInput{Source: source, IncludePi: input.IncludePi},
	}
	return StageJob{spec, digest}, nil
}

func (j StageJob) Insert(ctx context.Context, db database.Execer, userID string) error {
	_, err := db.Exec(ctx, `INSERT INTO olp.code_plugin_stage_jobs
 (id,created_by,source,include_pi,status,token_hash,bundle_digest,expires_at)
 VALUES ($1,$2,$3,$4,'staging',$5,nullif($6,''),now()+interval '5 minutes')`,
		j.JobID, userID, j.Input.Source, j.Input.IncludePi, protocol.Digest([]byte(j.Token)), j.digest)
	return err
}

func (o *Orchestrator) LaunchStage(ctx context.Context, job StageJob) error {
	id, spec := job.JobID, job.StageSpec
	ref, err := o.startContainer(ctx, func() (ContainerRef, error) { return o.driver.RunStage(ctx, spec) })
	if err != nil {
		return errors.Join(err, o.failStage(ctx, id, ref, "Stage container failed to start", ""))
	}
	tag, err := o.pool.Exec(ctx, `UPDATE olp.code_plugin_stage_jobs SET container_ref=$2,updated_at=now() WHERE id=$1 AND status='staging'`, id, ref)
	if err != nil {
		return errors.Join(err, o.failStage(ctx, id, ref, "Cannot save stage container", ""))
	}
	if tag.RowsAffected() == 0 {
		return o.remove(ctx, ref)
	}
	return nil
}

func (o *Orchestrator) stageSource(ctx context.Context, id string, input protocol.StageInput, archive []byte) (source, uploadURL, digest string, err error) {
	if archive == nil {
		return input.Source, "", "", input.Validate()
	}
	if len(archive) == 0 || len(archive) > o.config.MaxBundleBytes {
		return "", "", "", problem.Invalid("archive", "Invalid upload size.")
	}
	stored, putErr := o.bundles.Put(ctx, archive)
	if putErr != nil {
		return "", "", "", putErr
	}
	return "upload", o.config.ServerURL + "/code-runners/v1/stage-jobs/" + id + "/upload", stored, nil
}

func (o *Orchestrator) StageUpload(ctx context.Context, id, secret string) ([]byte, error) {
	var digest string
	err := o.pool.QueryRow(ctx, `SELECT bundle_digest FROM olp.code_plugin_stage_jobs WHERE id=$1 AND token_hash=$2
		AND status='staging' AND expires_at>now() AND bundle_digest IS NOT NULL`, id, protocol.Digest([]byte(secret))).Scan(&digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, problem.Forbidden()
	}
	if err != nil {
		return nil, err
	}
	return o.bundles.Get(ctx, digest)
}

func (o *Orchestrator) invalidateStage(tokenHash string) {
	if o.OnStageInvalidate != nil {
		o.OnStageInvalidate(tokenHash)
	}
}

func (o *Orchestrator) CompleteStageJob(ctx context.Context, id, secret string, p StagePayload) error {
	if o.driver == nil {
		return ErrDisabled
	}
	tokenHash := protocol.Digest([]byte(secret))
	var ref ContainerRef
	var pi bool
	err := o.pool.QueryRow(ctx, `UPDATE olp.code_plugin_stage_jobs SET token_hash=$3,updated_at=now()
		WHERE id=$1 AND token_hash=$2 AND status='staging' AND expires_at>now()
		RETURNING coalesce(container_ref,''),include_pi`, id, tokenHash, protocol.Digest([]byte(Token()))).Scan(&ref, &pi)
	if errors.Is(err, pgx.ErrNoRows) {
		return problem.Forbidden()
	}
	if err != nil {
		return err
	}
	o.invalidateStage(tokenHash)
	if p.ErrorDetail != "" {
		return o.failStage(ctx, id, ref, p.ErrorDetail, p.Logs)
	}
	digest, err := o.storeStage(ctx, p, pi)
	if err != nil {
		return errors.Join(err, o.failStage(ctx, id, ref, "Cannot verify or store staged bundle", p.Logs))
	}
	tag, err := o.pool.Exec(ctx, `UPDATE olp.code_plugin_stage_jobs SET status='ready',bundle_digest=$2,manifest=$3,
		suggested_origins=coalesce($4::jsonb,'[]'::jsonb),logs=$5,container_ref=NULL,updated_at=now(),expires_at=now()+interval '24 hours'
		WHERE id=$1 AND status='staging'`, id, digest, p.Manifest, p.SuggestedOrigins, redact(p.Logs))
	if err != nil {
		return errors.Join(err, o.failStage(ctx, id, ref, "Cannot save staged bundle", p.Logs))
	}
	if tag.RowsAffected() != 1 {
		return problem.Forbidden()
	}
	o.NotifyEvent(id, "ready")
	return o.remove(ctx, ref)
}

func (o *Orchestrator) failStage(parent context.Context, id string, ref ContainerRef, detail, logs string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	var tokenHash string
	err := o.pool.QueryRow(ctx, `UPDATE olp.code_plugin_stage_jobs SET status='failed',bundle_digest=NULL,container_ref=NULL,
		error_detail=$2,logs=$3,updated_at=now() WHERE id=$1 AND status IN ('queued','staging') RETURNING token_hash`, id, redact(detail), redact(logs)).Scan(&tokenHash)
	if err == nil {
		o.invalidateStage(tokenHash)
		o.NotifyEvent(id, "failed")
	} else if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return errors.Join(err, o.remove(ctx, ref))
}

func (o *Orchestrator) storeStage(ctx context.Context, p StagePayload, pi bool) (string, error) {
	m := p.Manifest
	invalid := problem.Invalid("bundle", "The archive must match the staged manifest.")
	if m == nil || m.Validate() != nil || m.Pi != pi || len(p.Bundle) == 0 || len(p.Bundle) > o.config.MaxBundleBytes {
		return "", invalid
	}
	for _, hint := range p.SuggestedOrigins {
		if _, err := protocol.ParseOrigin(hint.Origin); err != nil {
			return "", invalid
		}
	}
	if err := bundles.Verify(ctx, p.Bundle, *m); err != nil {
		return "", invalid
	}
	digest, err := o.bundles.Put(ctx, p.Bundle)
	if err != nil {
		return "", err
	}
	if digest != protocol.Digest(p.Bundle) {
		return "", invalid
	}
	return digest, nil
}
