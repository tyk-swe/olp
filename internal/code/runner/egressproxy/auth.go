package egressproxy

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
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
}

type cacheEntry struct {
	role    string
	grant   grant
	allowed bool
	expires time.Time
}

type authResult struct {
	grant     grant
	allowed   bool
	cacheable bool
}

const (
	cacheLimit        = 4096
	positiveCacheTTL  = 5 * time.Second
	negativeCacheTTL  = 1 * time.Second
	authLookupTimeout = 5 * time.Second
)

type authCache struct {
	sync.Mutex
	entries    map[string]cacheEntry
	generation uint64
}

func cacheKey(role, hash string) string {
	return role + ":" + hash
}

func (s *Server) InvalidateBuild(id string) {
	s.cache.invalidate(func(_ string, e cacheEntry) bool {
		return e.role == "runner" && (!e.allowed || e.grant.buildID == id)
	})
}

func (s *Server) InvalidateRunner(id string) {
	s.cache.invalidate(func(_ string, e cacheEntry) bool {
		return e.role == "runner" && (!e.allowed || e.grant.runnerID == id)
	})
}

func (s *Server) InvalidateStage(tokenHash string) {
	key := cacheKey("stage", tokenHash)
	s.cache.invalidate(func(k string, e cacheEntry) bool {
		return e.role == "stage" && (tokenHash == "" || k == key)
	})
	if tokenHash != "" {
		s.flight.Forget(key)
	}
}

func (c *authCache) invalidate(matches func(string, cacheEntry) bool) {
	c.Lock()
	defer c.Unlock()
	c.generation++
	maps.DeleteFunc(c.entries, matches)
}

func (c *authCache) get(key string, now time.Time) (cacheEntry, bool) {
	c.Lock()
	defer c.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		return cacheEntry{}, false
	}
	return entry, true
}

func (c *authCache) getOrGeneration(key string, now time.Time) (cacheEntry, bool, uint64) {
	c.Lock()
	defer c.Unlock()
	entry, ok := c.entries[key]
	if ok && now.Before(entry.expires) {
		return entry, true, c.generation
	}
	return cacheEntry{}, false, c.generation
}

func (c *authCache) put(key string, entry cacheEntry, generation uint64, now time.Time) {
	c.Lock()
	defer c.Unlock()
	if generation != c.generation {
		return
	}
	if len(c.entries) >= cacheLimit {
		maps.DeleteFunc(c.entries, func(_ string, v cacheEntry) bool { return !now.Before(v.expires) })
	}
	if _, exists := c.entries[key]; exists || len(c.entries) < cacheLimit {
		c.entries[key] = entry
	}
}

func isDefinitiveDenial(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows)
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
		return s.stage(ctx, hash)
	case "runner":
		return s.runner(ctx, hash)
	default:
		return grant{}, false
	}
}

func (s *Server) stage(ctx context.Context, hash string) (grant, bool) {
	return s.lookup(ctx, "stage", hash, func(lookupCtx context.Context) authResult {
		source, err := s.auth.StageSource(lookupCtx, hash)
		if err != nil {
			return authResult{cacheable: isDefinitiveDenial(err)}
		}
		if source == "" {
			return authResult{cacheable: true}
		}
		return authResult{grant: grant{source: source}, allowed: true, cacheable: true}
	})
}

func (s *Server) runner(ctx context.Context, hash string) (grant, bool) {
	return s.lookup(ctx, "runner", hash, func(lookupCtx context.Context) authResult {
		r, err := s.auth.Runner(lookupCtx, hash)
		if err != nil {
			return authResult{cacheable: isDefinitiveDenial(err)}
		}
		if r.RunnerID == "" || r.BuildID == "" || r.EgressMode.Validate() != nil {
			return authResult{cacheable: true}
		}
		origins := make(map[string]protocol.Origin)
		if r.EgressMode == protocol.EgressAllowlist {
			for _, raw := range r.AllowedOrigins {
				o, err := protocol.ParseOrigin(raw)
				if err != nil {
					return authResult{cacheable: true}
				}
				origins[o.Scheme+"://"+o.Address] = o
			}
		}
		return authResult{
			grant:     grant{runnerID: r.RunnerID, buildID: r.BuildID, mode: r.EgressMode, origins: origins},
			allowed:   true,
			cacheable: true,
		}
	})
}

func (s *Server) lookup(ctx context.Context, role, hash string, load func(context.Context) authResult) (grant, bool) {
	key := cacheKey(role, hash)
	if entry, ok := s.cache.get(key, time.Now()); ok {
		return entry.grant, entry.allowed
	}
	ch := s.flight.DoChan(key, func() (any, error) {
		entry, ok, generation := s.cache.getOrGeneration(key, time.Now())
		if ok {
			return authResult{grant: entry.grant, allowed: entry.allowed}, nil
		}
		lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), authLookupTimeout)
		defer cancel()
		res := load(lookupCtx)
		if res.cacheable {
			ttl := negativeCacheTTL
			if res.allowed {
				ttl = positiveCacheTTL
			}
			now := time.Now()
			s.cache.put(key, cacheEntry{
				role:    role,
				grant:   res.grant,
				allowed: res.allowed,
				expires: now.Add(ttl),
			}, generation, now)
		}
		return res, nil
	})
	select {
	case <-ctx.Done():
		return grant{}, false
	case res := <-ch:
		if res.Err != nil {
			return grant{}, false
		}
		r, ok := res.Val.(authResult)
		if !ok {
			return grant{}, false
		}
		return r.grant, r.allowed
	}
}
