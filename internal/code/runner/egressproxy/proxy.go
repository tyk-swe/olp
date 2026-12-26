package egressproxy

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"golang.org/x/sync/singleflight"
)

type Config struct {
	Pool           *pgxpool.Pool
	Authorizer     Authorizer
	Shared         *coordination.Client
	InstallationID string
	OnBlocked      func(context.Context, string, protocol.BlockedOriginEvent)
}

type Server struct {
	auth    Authorizer
	cache   authCache
	flight  singleflight.Group
	blocked blockedStore
}

func NewServer(cfg Config) (*Server, error) {
	auth := cfg.Authorizer
	if auth == nil {
		if cfg.Pool == nil {
			return nil, errors.New("egress proxy requires an authorizer or database pool")
		}
		auth = postgres{cfg.Pool}
	}
	return &Server{
		auth:  auth,
		cache: authCache{entries: make(map[string]cacheEntry)},
		blocked: blockedStore{
			shared: cfg.Shared, notify: cfg.OnBlocked,
			prefix:  coordination.Namespace(cfg.InstallationID) + "runner:blocked:",
			history: make(map[string]*history),
		},
	}, nil
}

func (s *Server) Handler() http.Handler { return s }

func (s *Server) HTTPServer(addr string) *http.Server {
	lifetime, stop := context.WithCancel(context.Background())
	server := &http.Server{
		Addr: addr,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				s.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(lifetime, cancel)()
			s.ServeHTTP(w, r.WithContext(ctx))
		}),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		ErrorLog: log.New(io.Discard, "", 0),
	}
	server.RegisterOnShutdown(stop)
	return server
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	g, ok := s.authenticate(ctx, r.Header)
	cancel()
	if !ok {
		w.Header().Set("Proxy-Authenticate", `Basic realm="egress"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	origin := requestOrigin(r)
	target, allowed := g.destination(origin)
	if !allowed {
		if g.mode == protocol.EgressAllowlist && origin != "" {
			s.blocked.record(r.Context(), g.runnerID, protocol.BlockedOriginEvent{
				Origin: origin, Method: r.Method, OccurredAt: time.Now().UTC(),
			})
		}
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect {
		tunnel(w, r, target)
		return
	}
	forward(w, r, target)
}

func requestOrigin(r *http.Request) string {
	if r.URL.User != nil || r.URL.Host != r.Host || r.Host == "" || len(r.Host) > 260 {
		return ""
	}
	host := strings.ToLower(r.Host)
	if r.Method == http.MethodConnect {
		if r.RequestURI != r.Host {
			return ""
		}
		return "https://" + host
	}
	if r.URL.Scheme != "http" {
		return ""
	}
	return "http://" + host
}

func (g grant) destination(origin string) (protocol.Origin, bool) {
	if g.mode == protocol.EgressAllowlist {
		target, ok := g.origins[origin]
		return target, ok
	}
	address, https := strings.CutPrefix(origin, "https://")
	host, port, err := net.SplitHostPort(address)
	policy := egress.Policy{Strict: true}
	if !https || err != nil || port != "443" || host == "localhost" || strings.HasSuffix(host, ".") || policy.ValidateHost(address) != nil {
		return protocol.Origin{}, false
	}
	if g.mode != protocol.EgressPublicHTTPS && !stageHost(g.source, host) {
		return protocol.Origin{}, false
	}
	return protocol.Origin{Scheme: "https", Address: address, Policy: policy}, true
}

func stageHost(source, host string) bool {
	switch host {
	case "registry.npmjs.org", "github.com", "raw.githubusercontent.com", "codeload.github.com":
		return true
	}
	u, err := url.Parse(strings.TrimPrefix(source, "git+"))
	return err == nil && u.Scheme == "https" && u.User == nil && strings.EqualFold(u.Hostname(), host)
}

func forward(w http.ResponseWriter, r *http.Request, target protocol.Origin) {
	transport := target.Policy.Transport(30 * time.Second)
	transport.Proxy = nil
	transport.DisableKeepAlives = true

	proxy := httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Host = target.Address
			p.Out.Host = target.Address
			p.Out.Trailer = nil
			p.Out.Header.Del("Upgrade")
			p.Out.Header.Del("Connection")
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	proxy.ServeHTTP(w, r)
}

func tunnel(w http.ResponseWriter, r *http.Request, target protocol.Origin) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	upstream, err := target.Policy.DialContext(ctx, "tcp", target.Address)
	cancel()
	if errors.Is(err, egress.ErrUnsafeDestination) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()
	client, buffer, err := http.NewResponseController(w).Hijack()
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = client.Close() }()
	stop := context.AfterFunc(r.Context(), func() { _ = client.Close(); _ = upstream.Close() })
	defer stop()
	deadline := time.Now().Add(time.Hour)
	_ = client.SetDeadline(deadline)
	_ = upstream.SetDeadline(deadline)
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := io.Copy(upstream, buffer.Reader)
		if tcp, ok := upstream.(*net.TCPConn); ok && err == nil {
			_ = tcp.CloseWrite()
			return
		}
		_ = upstream.Close()
	}()
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	_ = upstream.Close()
	<-done
}
