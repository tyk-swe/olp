package admin

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type stageInput struct {
	protocol.StageInput
	Archive  []byte `json:"archive"`
	Filename string `json:"filename"`
}

func (in stageInput) upload(ctx context.Context) ([]byte, error) {
	if in.Archive == nil && in.Filename == "" {
		return nil, in.StageInput.Validate()
	}
	if in.Source != "" || len(in.Archive) == 0 || len(in.Archive) > bundles.MaxCompressed {
		return nil, problem.Invalid("archive", "Supply either a package source or a nonempty upload.")
	}
	ext := filepath.Ext(in.Filename)
	if filepath.Base(in.Filename) != in.Filename || strings.ContainsAny(in.Filename, "\\:\x00") || len(in.Filename) <= len(ext) || len(in.Filename) > 214 || (ext != ".js" && ext != ".mjs" && ext != ".ts" && ext != ".tgz") {
		return nil, problem.Invalid("filename", "Use a .tgz, .js, .mjs or .ts filename.")
	}
	dir, err := os.MkdirTemp("", "olp-upload-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.WriteFile(filepath.Join(dir, in.Filename), in.Archive, 0600); err != nil {
		return nil, err
	}
	data, _, err := bundles.Pack(ctx, dir)
	return data, err
}

func (a *API) stage(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var in stageInput
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.Create("code_plugin_stage_jobs", nil, p.UserID())
	_, stored, err := access.Preflight(a.server, r, plan, in, access.Unlocked)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if stored != nil {
		return *stored, nil
	}
	data, err := in.upload(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	job, err := a.Orchestrator.PrepareStage(r.Context(), in.StageInput, data)
	if err != nil {
		return httpkit.Reply{}, err
	}
	reply, err := access.Mutate(a.server, r, plan, in, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		return changeReply("code_plugin_stage_job", "create", job.JobID, nil, job.Insert(r.Context(), tx, p.UserID()))
	})
	if _, fresh := reply.Body.(change); err == nil && fresh {
		if launchErr := a.Orchestrator.LaunchStage(r.Context(), job); launchErr != nil {
			return httpkit.Reply{}, launchErr
		}
	}
	return reply, err
}

type stageJob struct {
	ID               string                     `json:"id"`
	Source           string                     `json:"source"`
	IncludePi        bool                       `json:"include_pi"`
	Status           protocol.StageStatus       `json:"status"`
	Manifest         *protocol.Manifest         `json:"manifest"`
	SuggestedOrigins []protocol.SuggestedOrigin `json:"suggested_origins"`
	BundleDigest     *string                    `json:"bundle_digest"`
	ErrorDetail      *string                    `json:"error_detail"`
	Logs             string                     `json:"logs"`
	CreatedAt        time.Time                  `json:"created_at"`
	UpdatedAt        time.Time                  `json:"updated_at"`
	ExpiresAt        time.Time                  `json:"expires_at"`
}

func (a *API) getStage(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var j stageJob
	err = a.server.Pool.QueryRow(r.Context(), `SELECT id::text,source,include_pi,status,manifest,suggested_origins,
 CASE WHEN status IN ('ready','approved') THEN bundle_digest END,error_detail,logs,created_at,updated_at,expires_at
 FROM olp.code_plugin_stage_jobs WHERE id=$1 AND created_by=$2`, id, p.UserID()).Scan(&j.ID, &j.Source, &j.IncludePi, &j.Status, &j.Manifest, &j.SuggestedOrigins, &j.BundleDigest, &j.ErrorDetail, &j.Logs, &j.CreatedAt, &j.UpdatedAt, &j.ExpiresAt)
	return httpkit.OK(j), err
}

func (a *API) approveStage(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	in, err := readPermissions(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.Row("code_plugin_stage_jobs", id), in, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		var digest string
		var m protocol.Manifest
		err := tx.QueryRow(r.Context(), `UPDATE olp.code_plugin_stage_jobs SET status='approved',updated_at=now()
 WHERE id=$1 AND created_by=$2 AND status='ready' AND expires_at>now() AND bundle_digest IS NOT NULL
 RETURNING bundle_digest,manifest`, id, p.UserID()).Scan(&digest, &m)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := m.Validate(); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return insertBuild(r.Context(), tx, p.UserID(), m, &digest, in)
	})
}
