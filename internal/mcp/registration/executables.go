package registration

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/mcp/stdio"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

const mcpPermitPurpose = "mcp_executable_permit"

type Executables struct {
	dir   *stdio.Directory
	query database.Queryer
}

func NewExecutables(dir *stdio.Directory, query database.Queryer) *Executables {
	return &Executables{dir: dir, query: query}
}

type executablePermission struct {
	stdio.File
	Permitted bool `json:"permitted"`
}

type executablePermitInput struct {
	Digest          string `json:"digest"`
	AcknowledgeRisk bool   `json:"acknowledge_risk"`
}

func (e *Executables) available() error {
	if e == nil || e.dir == nil {
		return problem.Fail(http.StatusNotFound, "mcp_executables_disabled", "This deployment does not enable native MCP executables.")
	}
	return nil
}

func (e *Executables) permitted(ctx context.Context, name, digest string) (bool, error) {
	var permitted bool
	err := e.query.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.mcp_executable_permissions WHERE executable=$1 AND digest=$2)", name, digest).Scan(&permitted)
	return permitted, err
}

func (e *Executables) describe(ctx context.Context, name string) (executablePermission, error) {
	if err := e.available(); err != nil {
		return executablePermission{}, err
	}
	file, err := e.dir.Describe(name)
	if err != nil {
		return executablePermission{}, problem.Fail(http.StatusNotFound, "mcp_executable_unavailable", "The installed executable is unavailable.")
	}
	permitted, err := e.permitted(ctx, file.Name, file.Digest)
	return executablePermission{File: file, Permitted: permitted}, err
}

func (s *Server) registerExecutables(mux *http.ServeMux) {
	s.access.Route(mux, "GET /api/v1/mcp-executables", s.listExecutables)
	s.access.Route(mux, "POST /api/v1/mcp-executables/{executable}/review", s.reviewExecutable)
	s.access.Route(mux, "POST /api/v1/mcp-executables/{executable}/permit", s.permitExecutable)
	s.access.Route(mux, "DELETE /api/v1/mcp-executables/{executable}/permissions/{digest}", s.revokeExecutable)
}

func (s *Server) listExecutables(_ *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	if s.executables == nil || s.executables.dir == nil {
		return httpkit.OK(struct {
			Enabled bool         `json:"enabled"`
			Items   []stdio.File `json:"items"`
		}{Enabled: false, Items: []stdio.File{}}), nil
	}
	files, err := s.executables.dir.List()
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusServiceUnavailable, "mcp_executable_dir_unreadable", "OLP cannot read the configured MCP executable directory.")
	}
	return httpkit.OK(struct {
		Enabled bool         `json:"enabled"`
		Items   []stdio.File `json:"items"`
	}{Enabled: true, Items: files}), nil
}

func (s *Server) reviewExecutable(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	file, err := s.executables.describe(r.Context(), r.PathValue("executable"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(file), nil
}

func (s *Server) permitExecutable(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input executablePermitInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if !ids.ValidExecutableDigest(input.Digest) {
		return httpkit.Reply{}, problem.Invalid("digest", "Use the reviewed executable digest.")
	}
	if !input.AcknowledgeRisk {
		return httpkit.Reply{}, problem.Invalid("acknowledge_risk", "Acknowledge that this executable runs with the process's native privileges outside confinement.")
	}
	file, err := s.executables.describe(r.Context(), r.PathValue("executable"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	if file.Digest != input.Digest {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "executable_changed", "The executable changed. Review the installed build again.")
	}
	return access.Transact(s.access, r, access.Change("mcp_executable_permissions", r.PathValue("executable")), access.Unlocked, func(tx pgx.Tx, principal authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if err := s.access.ConsumeRecent(r, tx, principal, mcpPermitPurpose, ""); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(r.Context(), "INSERT INTO olp.mcp_executable_permissions(executable,digest,approved_by) VALUES($1,$2,$3) ON CONFLICT(executable,digest) DO NOTHING", file.Name, file.Digest, principal.ID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusCreated, Body: executablePermission{File: file.File, Permitted: true}}, access.Event{Action: "mcp_executable.permit", Resource: "mcp_executable", ID: file.Digest}, nil
	})
}

func (s *Server) revokeExecutable(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return access.Transact(s.access, r, access.Change("mcp_executable_permissions", r.PathValue("executable")), access.Unlocked, func(tx pgx.Tx, _ authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if _, err := tx.Exec(r.Context(), "DELETE FROM olp.mcp_executable_permissions WHERE executable=$1 AND digest=$2", r.PathValue("executable"), r.PathValue("digest")); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{Action: "mcp_executable.revoke", Resource: "mcp_executable", ID: r.PathValue("digest")}, nil
	})
}

func (e *Executables) Start(ctx context.Context, binding *routing.MCPStdioBinding, timeout time.Duration) (*stdio.Process, error) {
	if e.available() != nil || !binding.Valid() {
		return nil, upstream.ErrTransport
	}
	permitted, err := e.permitted(ctx, binding.Executable, binding.Digest)
	if err != nil || !permitted {
		return nil, upstream.ErrTransport
	}
	return e.dir.Start(ctx, binding.Executable, binding.Digest, timeout)
}
