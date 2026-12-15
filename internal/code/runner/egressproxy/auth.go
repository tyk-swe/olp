package egressproxy

import (
	"context"
	"encoding/base64"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type Runner struct {
	RunnerID, BuildID string
	EgressMode        protocol.EgressMode
	AllowedOrigins    []string
}

type Authorizer interface {
	StageSource(ctx context.Context, tokenHash string) (string, error)
	Runner(ctx context.Context, fingerprint string) (Runner, error)
}

type postgres struct{ pool *pgxpool.Pool }

func (p postgres) StageSource(ctx context.Context, hash string) (string, error) {
	var source string
	err := p.pool.QueryRow(ctx, `SELECT source FROM olp.code_plugin_stage_jobs
		WHERE token_hash=$1 AND status IN ('queued','staging') AND expires_at>now()`, hash).Scan(&source)
	return source, err
}

func (p postgres) Runner(ctx context.Context, hash string) (Runner, error) {
	var r Runner
	err := p.pool.QueryRow(ctx, `SELECT r.id::text,b.id::text,b.egress_mode,b.allowed_origins
		FROM olp.code_plugin_runners r JOIN olp.code_plugin_builds b ON b.id=r.build_id
		WHERE r.fingerprint=$1 AND r.placement='managed' AND r.execution_mode='container'
		AND r.revoked_at IS NULL AND b.revoked_at IS NULL`, hash).
		Scan(&r.RunnerID, &r.BuildID, &r.EgressMode, &r.AllowedOrigins)
	return r, err
}

type grant struct {
	runnerID, buildID, source string
	mode                      protocol.EgressMode
	origins                   map[string]protocol.Origin
	expires                   time.Time
}

const cacheLimit = 4096

type runnerCache struct {
	sync.Mutex
	entries    map[string]grant
	generation uint64
}

func (s *Server) InvalidateBuild(id string) {
	s.cache.invalidate(func(_ string, g grant) bool { return g.buildID == id })
}

func (s *Server) InvalidateRunner(id string) {
	s.cache.invalidate(func(_ string, g grant) bool { return g.runnerID == id })
}

func (c *runnerCache) invalidate(matches func(string, grant) bool) {
	c.Lock()
	defer c.Unlock()
	c.generation++
	maps.DeleteFunc(c.entries, matches)
}

func (s *Server) authenticate(ctx context.Context, h http.Header) (grant, bool) {
	values := h.Values("Proxy-Authorization")
	if len(values) != 1 {
		return grant{}, false
	}
	scheme, encoded, _ := strings.Cut(values[0], " ")
	if !strings.EqualFold(scheme, "Basic") {
		return grant{}, false
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	role, token, _ := strings.Cut(string(raw), ":")
	if err != nil || token == "" {
		return grant{}, false
	}
	hash := protocol.Digest([]byte(token))
	switch role {
	case "stage":
		source, err := s.auth.StageSource(ctx, hash)
		return grant{source: source}, err == nil && source != ""
	case "runner":
		return s.runner(ctx, hash)
	default:
		return grant{}, false
	}
}

func (s *Server) runner(ctx context.Context, hash string) (grant, bool) {
	c := &s.cache
	c.Lock()
	cached, generation := c.entries[hash], c.generation
	c.Unlock()
	now := time.Now()
	if now.Before(cached.expires) {
		return cached, true
	}
	r, err := s.auth.Runner(ctx, hash)
	if err != nil || r.RunnerID == "" || r.BuildID == "" || r.EgressMode.Validate() != nil {
		return grant{}, false
	}
	origins := make(map[string]protocol.Origin)
	if r.EgressMode == protocol.EgressAllowlist {
		for _, raw := range r.AllowedOrigins {
			o, err := protocol.ParseOrigin(raw)
			if err != nil {
				return grant{}, false
			}
			origins[o.Scheme+"://"+o.Address] = o
		}
	}
	g := grant{runnerID: r.RunnerID, buildID: r.BuildID, mode: r.EgressMode, origins: origins, expires: now.Add(5 * time.Second)}
	c.Lock()
	defer c.Unlock()
	if generation != c.generation {
		return g, true
	}
	if len(c.entries) >= cacheLimit {
		maps.DeleteFunc(c.entries, func(_ string, v grant) bool { return !now.Before(v.expires) })
	}
	if len(c.entries) < cacheLimit {
		c.entries[hash] = g
	}
	return g, true
}
