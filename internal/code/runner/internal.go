package runner

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func bearer(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 || !ids.ValidSHA256(token) {
		return ""
	}
	return token
}

func controlError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	if p, ok := errors.AsType[*problem.Problem](err); ok {
		status = p.Status
	} else if errors.Is(err, pgx.ErrNoRows) {
		status = http.StatusForbidden
	}
	http.Error(w, http.StatusText(status), status)
}

func (s *Service) completeStage(w http.ResponseWriter, r *http.Request) {
	id, token := r.PathValue("id"), bearer(r)
	if token == "" || !ids.Valid(id) || s.Orchestrator == nil {
		http.Error(w, "Invalid stage", http.StatusUnauthorized)
		return
	}
	var payload runtime.StagePayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*bundles.MaxCompressed)).Decode(&payload); err != nil {
		http.Error(w, "Invalid stage payload", 400)
		return
	}
	if err := s.Orchestrator.CompleteStageJob(r.Context(), id, token, payload); err != nil {
		controlError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) stageUpload(w http.ResponseWriter, r *http.Request) {
	id, token := r.PathValue("id"), bearer(r)
	if token == "" || !ids.Valid(id) || s.Orchestrator == nil {
		http.Error(w, "Invalid stage", http.StatusUnauthorized)
		return
	}
	data, err := s.Orchestrator.StageUpload(r.Context(), id, token)
	if err != nil {
		controlError(w, err)
		return
	}
	archive(w, data)
}

func archive(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "application/zstd")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Service) bundle(w http.ResponseWriter, r *http.Request) {
	digest, token := r.PathValue("digest"), bearer(r)
	if token == "" || !ids.ValidSHA256(digest) {
		http.Error(w, "Invalid bundle request", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	var allowed bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM olp.code_plugin_builds b
 WHERE b.bundle_digest=$1 AND b.revoked_at IS NULL AND
 (EXISTS(SELECT FROM olp.code_plugin_runners r JOIN olp.code_plugin_authority a ON a.id=r.id
 WHERE r.build_id=b.id AND a.authorized AND r.desired_state='running' AND r.fingerprint=$2)
 OR EXISTS(SELECT FROM olp.code_plugin_connect_tokens t WHERE t.build_id=b.id AND t.token_hash=$2 AND t.consumed_at IS NULL AND t.expires_at>now())))`, digest, protocol.Digest([]byte(token))).Scan(&allowed)
	if err != nil {
		controlError(w, err)
		return
	}
	if !allowed {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	data, err := s.Bundles.Get(ctx, digest)
	if err != nil || protocol.Digest(data) != digest {
		controlError(w, err)
		return
	}
	archive(w, data)
}

type redemption struct {
	AllowedOrigins []string          `json:"allowed_origins"`
	Manifest       protocol.Manifest `json:"manifest"`
	Provider       string            `json:"provider"`
	RunnerToken    string            `json:"runner_token"`
	Options        json.RawMessage   `json:"options"`
	BundleURL      string            `json:"bundle_url"`
	BundleDigest   string            `json:"bundle_digest"`
	Source         string            `json:"source"`
}

func (s *Service) redeem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || !ids.ValidSHA256(in.Code) {
		http.Error(w, "Invalid code", 400)
		return
	}
	out := redemption{RunnerToken: runtime.Token(), Options: json.RawMessage("{}")}
	err := s.pool.QueryRow(r.Context(), `WITH redeemed AS (
 UPDATE olp.code_plugin_connect_tokens t SET consumed_at=now()
 FROM olp.code_plugin_builds b,olp.users u
 WHERE t.token_hash=$1 AND t.consumed_at IS NULL AND t.expires_at>now()
 AND t.build_id=b.id AND b.revoked_at IS NULL AND b.egress_mode='allowlist' AND u.id=t.owner_id AND u.active AND u.oidc_authorized
 AND (u.access_scope='global' OR EXISTS(SELECT FROM olp.effective_project_members m WHERE m.user_id=u.id AND m.project_id=t.project_id))
 RETURNING t.project_id,t.owner_id,t.build_id,t.provider,t.name,b.manifest,b.bundle_digest,b.allowed_origins
 ), paired AS (
 INSERT INTO olp.code_plugin_runners(id,project_id,owner_id,build_id,provider,name,placement,fingerprint,settings_digest,etag)
 SELECT $2,project_id,owner_id,build_id,provider,name,'paired',$3,$4,$5 FROM redeemed RETURNING id
 ) SELECT manifest,provider,coalesce(bundle_digest,''),allowed_origins FROM redeemed,paired`, protocol.Digest([]byte(in.Code)), ids.New(), protocol.Digest([]byte(out.RunnerToken)), protocol.Digest(out.Options), ids.New()).Scan(&out.Manifest, &out.Provider, &out.BundleDigest, &out.AllowedOrigins)
	if err != nil {
		controlError(w, err)
		return
	}
	out.Source = out.Manifest.Source
	if out.BundleDigest != "" {
		out.BundleURL = "/code-runners/v1/bundles/" + out.BundleDigest
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}
