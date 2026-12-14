package runner

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/runner/link"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

var errOffline = errors.New("provider runner unavailable")

type Service struct {
	relay    *Relay
	pool     *pgxpool.Pool
	secrets  secrets.SecretStore
	mu       sync.Mutex
	clients  map[string]*session
	draining chan struct{}
}

type session struct {
	id, runnerID, buildID string
	peer                  *link.Peer
	pairing               protocol.Pairing
	gate                  chan struct{}
	mu                    sync.Mutex
	pool                  string
	cancel                context.CancelFunc
	digest                string
}

func New(pool *pgxpool.Pool, vault secrets.SecretStore, shared *coordination.Client) *Service {
	return &Service{draining: make(chan struct{}), relay: NewRelay(shared, vault), pool: pool, secrets: vault, clients: make(map[string]*session)}
}

func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+protocol.ConnectPath, s.connect)
}

func (s *Service) connect(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 64 || len(r.Header.Values("Authorization")) != 1 || r.URL.RawQuery != "" {
		http.Error(w, "Invalid pairing", http.StatusUnauthorized)
		return
	}
	if _, err := hex.DecodeString(token); err != nil {
		http.Error(w, "Invalid pairing", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	c, initial, err := s.claim(ctx, protocol.Digest([]byte(token)))
	if err != nil {
		http.Error(w, "Pairing unavailable", http.StatusUnauthorized)
		return
	}
	defer s.release(ctx, c)
	peer, err := link.Accept(ctx, w, r)
	if err != nil {
		return
	}
	defer func() { _ = peer.Close() }()
	concurrency.PermitFromContext(ctx).Release()
	c.peer = peer
	c.gate <- struct{}{}
	if !s.attach(c) {
		return
	}
	relayDone, stop, err := s.listen(ctx, c)
	if err != nil {
		return
	}
	defer stop()
	if err := s.initialize(ctx, c, initial); err != nil {
		return
	}
	c.done()
	ticker := time.NewTicker(8 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-relayDone:
			return
		case <-s.draining:
			_ = c.acquire(ctx)
			return
		case <-peer.Done():
			return
		case <-ticker.C:
			if !s.heartbeat(ctx, c) {
				return
			}
		}
	}
}

func (s *Service) attach(c *session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.draining:
		return false
	default:
	}
	if s.clients[c.runnerID] != nil {
		return false
	}
	s.clients[c.runnerID] = c
	return true
}

func (s *Service) session(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clients[id]
}

func (c *session) acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.peer.Done():
		return errOffline
	case c.gate <- struct{}{}:
		return nil
	}
}

func (c *session) done() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	c.cancel = nil
	c.pool = ""
	<-c.gate
}

func (s *Service) release(ctx context.Context, c *session) {
	s.mu.Lock()
	if s.clients[c.runnerID] == c {
		delete(s.clients, c.runnerID)
	}
	s.mu.Unlock()
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = s.pool.Exec(cleanup, `UPDATE olp.code_plugin_runners SET online_until=NULL,session_id=NULL WHERE id=$1 AND session_id=$2`, c.runnerID, c.id)
}

func (s *Service) Revoke(runnerID, poolID string) {
	c := s.session(runnerID)
	if c == nil {
		if s.relay == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if node, err := s.remoteSession(ctx, runnerID); err == nil {
			s.remoteRevoke(ctx, node, poolID)
		}
		return
	}
	c.revoke(poolID)
}

func (c *session) revoke(poolID string) {
	if poolID == "" {
		_ = c.peer.Close()
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pool == poolID && c.cancel != nil {
		c.cancel()
	}
}

func (s *Service) RevokeBuild(id string) {
	local := s.closeMatching(id, false)
	if s.relay == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sessions, err := database.QueryRowsFunc(ctx, s.pool, pgx.RowTo[string], `SELECT session_id::text FROM olp.code_plugin_runners
 WHERE build_id=$1 AND session_id IS NOT NULL AND online_until>now()`, id)
	if err != nil {
		return
	}
	var calls sync.WaitGroup
	for _, node := range sessions {
		if !slices.Contains(local, node) {
			calls.Go(func() { s.remoteRevoke(ctx, node, "") })
		}
	}
	calls.Wait()
}

func (s *Service) Drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.draining:
	default:
		close(s.draining)
	}
}

func (s *Service) Close(ctx context.Context) error {
	s.Drain()
	sessions := s.closeMatching("", true)
	if len(sessions) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE olp.code_plugin_runners SET session_id=NULL, online_until=NULL WHERE session_id=ANY($1::uuid[])`, sessions)
	return err
}

func (s *Service) closeMatching(buildID string, shutdown bool) []string {
	var sessions []string
	s.mu.Lock()
	var peers []*link.Peer
	for _, c := range s.clients {
		if shutdown || c.buildID == buildID {
			peers = append(peers, c.peer)
			sessions = append(sessions, c.id)
		}
	}
	s.mu.Unlock()
	for _, p := range peers {
		_ = p.Close()
	}
	return sessions
}
