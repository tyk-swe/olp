// Package access owns installation identity and management transactions.
package access

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/audit"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const SessionCookie = "__Host-olp_session"
const CSRFCookie = "__Host-olp_csrf"
const RecentCookie = "__Host-olp_recent_auth"
const csrfHeader = "X-CSRF-Token"
const SessionTTL = 24 * time.Hour

type Config struct {
	ConsumeRecent        func(ctx context.Context, tx pgx.Tx, digest []byte, sessionID, purpose, resource string) error
	Pool                 *pgxpool.Pool
	Installation, Origin string
	Auth                 *secrets.AuthKey
	Keys                 *secrets.KeyRing
	Egress               *egress.Policy
	Log                  *slog.Logger

	OIDCClient         *http.Client
	ClientIP           func(*http.Request) string
	LimitsEnforced     bool
	LocalLoginDisabled bool
}

type Server struct {
	Pool                 *pgxpool.Pool
	installation, Origin string
	auth                 *secrets.AuthKey
	keys                 *secrets.KeyRing
	Egress               *egress.Policy

	log                *slog.Logger
	oidcClient         *http.Client
	resolveClientIP    func(*http.Request) string
	consumeRecent      func(ctx context.Context, tx pgx.Tx, digest []byte, sessionID, purpose, resource string) error
	limitsEnforced     bool
	localLoginDisabled bool
}

func New(cfg Config) *Server {
	return &Server{
		Pool: cfg.Pool, installation: cfg.Installation,
		Origin: strings.TrimSuffix(cfg.Origin, "/"), auth: cfg.Auth, keys: cfg.Keys,
		Egress: cfg.Egress, log: cfg.Log, oidcClient: cmp.Or(cfg.OIDCClient, egress.IdentityHTTPClient()), resolveClientIP: cfg.ClientIP,
		consumeRecent: cfg.ConsumeRecent, limitsEnforced: cfg.LimitsEnforced, localLoginDisabled: cfg.LocalLoginDisabled,
	}
}

func PrepareInstallation(ctx context.Context, pool *pgxpool.Pool, installation string, auth *secrets.AuthKey, keys *secrets.KeyRing) error {
	expected := auth.Digest(secrets.InstallationDigest, "identity")
	var fingerprint []byte
	var active *int
	if err := pool.QueryRow(ctx, "SELECT auth_fingerprint,active_key_version FROM olp.installation WHERE singleton").Scan(&fingerprint, &active); err != nil {
		return err
	}
	if err := checkInstallationKeys(fingerprint, expected, active, keys.Active); err != nil {
		return err
	}
	if fingerprint != nil && active != nil {
		_, err := keys.VerifyAll(ctx, pool, installation)
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := database.Acquire(ctx, tx, database.InstallationScope(database.Exclusive)); err != nil {
		return err
	}
	if err = tx.QueryRow(ctx, "SELECT auth_fingerprint,active_key_version FROM olp.installation WHERE singleton FOR UPDATE").Scan(&fingerprint, &active); err != nil {
		return err
	}
	if err = checkInstallationKeys(fingerprint, expected, active, keys.Active); err != nil {
		return err
	}
	if _, err = keys.VerifyAll(ctx, tx, installation); err != nil {
		return err
	}
	if err = database.BindInstallationKeys(ctx, tx, expected, keys.Active); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func checkInstallationKeys(fingerprint, expected []byte, active *int, wantActive int) error {
	if fingerprint != nil && !hmac.Equal(fingerprint, expected) {
		return errors.New("authentication key does not match the installation")
	}
	if active != nil && *active != wantActive {
		return errors.New("master key active version differs; run master-key reencrypt or reload the current ring")
	}
	return nil
}

func (s *Server) LimitsEnforced() bool { return s.limitsEnforced }

func (s *Server) LocalLoginDisabled() bool { return s.localLoginDisabled }

func (s *Server) IdentityClient() *http.Client { return s.oidcClient }

// DigestEndUser computes the installation- and project-scoped HMAC-SHA256
// digest for a raw end-user identifier without retaining the raw value.
func (s *Server) DigestEndUser(projectID *string, identifier string) string {
	return secrets.DigestEndUser(s.auth, projectID, identifier)
}

func (s *Server) checkBrowser(r *http.Request, policy browserPolicy) error {
	if err := checkCookies(r); err != nil {
		return err
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		origins := r.Header.Values("Origin")
		session, _ := r.Cookie(SessionCookie)
		requiresOrigin := session != nil || len(origins) > 0
		if requiresOrigin && (len(origins) != 1 || origins[0] != s.Origin) {
			return problem.Fail(403, "origin_denied", "Use the configured console origin.")
		}
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" && policy != crossSiteNavigation {
		return problem.Fail(403, "origin_denied", "Cross-site access is not allowed.")
	}
	return nil
}

// serve applies the management transport guards, runs fn, and writes its
// Reply or problem.
func (s *Server) serve(o routeOptions, fn func(*http.Request) (httpkit.Reply, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, cancel, err := s.guard(w, r, o)
		defer cancel()
		var result httpkit.Reply
		if err == nil {
			result, err = fn(r)
		}
		if err != nil {
			s.writeProblem(w, err)
			return
		}
		if result.ETag != "" {
			w.Header().Set("ETag", `"`+result.ETag+`"`)
		}
		if result.ParentMutation != nil {
			w.Header().Set("OLP-Previous-Parent-ETag", `"`+result.ParentMutation.Previous+`"`)
			w.Header().Set("OLP-Parent-ETag", `"`+result.ParentMutation.Current+`"`)
		}
		if result.Location != "" {
			w.Header().Set("Location", result.Location)
		}
		if result.CSRF != "" {
			w.Header().Set(csrfHeader, result.CSRF)
		}
		for _, cookie := range result.Cookies {
			http.SetCookie(w, cookie)
		}
		s.writeReply(w, r, o, result)
	}
}

func (s *Server) writeReply(w http.ResponseWriter, r *http.Request, o routeOptions, result httpkit.Reply) {
	status := cmp.Or(result.Status, http.StatusOK)
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	sensitive := result.CSRF != "" || len(result.Cookies) != 0
	compress := read && result.Body != nil && !sensitive && !o.noCompress
	if compress {
		w.Header().Set("Vary", "Accept-Encoding")
	}
	if read && status == http.StatusOK && result.ETag != "" && o.public && o.publicRevalidate && !sensitive {
		w.Header().Set("Cache-Control", "public, no-cache")
		if httpwire.IfNoneMatch(strings.Join(r.Header.Values("If-None-Match"), ","), w.Header().Get("ETag")) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if result.Body == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if !read {
		w.WriteHeader(status)
		encoder := json.NewEncoder(w)
		encoder.SetEscapeHTML(!result.DisableHTMLEscaping)
		_ = encoder.Encode(result.Body)
		return
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(!result.DisableHTMLEscaping)
	if err := encoder.Encode(result.Body); err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Del("ETag")
		s.writeProblem(w, err)
		return
	}
	coding := ""
	if compress {
		coding = httpwire.ResponseCoding(r)
	}
	_ = httpwire.Compress(buf.Bytes(), coding).Write(w, r, status)
}

// serveStream is serve for a handler that writes its own response; a problem
// is written only while nothing has been committed. A later failure aborts the
// connection, so the client cannot mistake a truncated body for a whole one.
func (s *Server) serveStream(o routeOptions, fn func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, cancel, err := s.guard(w, r, o)
		defer cancel()
		tracker := &streamWriter{ResponseWriter: w}
		if err == nil {
			err = fn(tracker, r)
		}
		if err != nil {
			if tracker.committed {
				panic(http.ErrAbortHandler)
			}
			s.writeProblem(w, err)
		}
	}
}

type streamWriter struct {
	http.ResponseWriter
	committed bool
}

func (w *streamWriter) WriteHeader(status int) {
	w.committed = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *streamWriter) Write(data []byte) (int, error) {
	w.committed = true
	return w.ResponseWriter.Write(data)
}

func (w *streamWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (s *Server) writeProblem(w http.ResponseWriter, err error) {
	p, known := httpkit.ProblemFor(err)
	if !known {
		s.LogFailure("management request failed", err)
	}
	httpkit.RenderProblem(w, p)
}

// LogFailure logs an unexpected error by category only, because driver and
// wrapped errors can contain SQL values or credentials.
func (s *Server) LogFailure(message string, err error) {
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		s.log.Error(message, "error_type", fmt.Sprintf("%T", err), "sqlstate", pg.Code)
		return
	}
	s.log.Error(message, "error_type", fmt.Sprintf("%T", err))
}

func checkCookies(r *http.Request) error {
	seen := map[string]string{}
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, "__Host-olp_") {
			if value, ok := seen[c.Name]; ok && value != c.Value {
				return problem.Fail(400, "conflicting_cookie_values", "Conflicting authentication cookies were supplied.")
			}
			seen[c.Name] = c.Value
		}
	}
	return nil
}
func CookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}
func NewCookie(name, value string, ttl time.Duration, httpOnly bool) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: httpOnly, SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds())}
}
func ClearCookie(name string) *http.Cookie {
	c := NewCookie(name, "", 0, true)
	c.MaxAge = -1
	return c
}

// clientIPKey carries the client address guard resolved for a request.
type clientIPKey struct{}

// clientIP resolves the request's client address through the trusted-proxy
// resolver when one is configured.
func (s *Server) ClientIP(r *http.Request) string {
	if s.resolveClientIP != nil {
		return s.resolveClientIP(r)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// auditSource returns the client address guard resolved for r, falling back
// to the peer address for requests that did not pass through guard.
func auditSource(r *http.Request) string {
	if r == nil {
		return ""
	}
	source, ok := r.Context().Value(clientIPKey{}).(string)
	if !ok {
		source, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	return source
}

// Audit records a metadata-only audit event inside the mutation's
// transaction, attributed to actor.
func Audit(ctx context.Context, tx pgx.Tx, r *http.Request, actor authz.Actor, action, resource, id, outcome string) error {
	return AuditForProject(ctx, tx, r, actor, action, resource, id, outcome, nil)
}

func auditUserAgentFamily(r *http.Request) string {
	if r == nil {
		return "other"
	}
	agent := r.UserAgent()
	for _, known := range []string{"Firefox", "Chrome", "Safari", "curl"} {
		if strings.Contains(agent, known) {
			return known
		}
	}
	return "other"
}

// AuditItem describes one verified resource event to record in a batch.
// ProjectID is recorded as supplied (including nil for installation-scoped
// resources) without querying olp tables for a fallback project.
type AuditItem struct {
	Action    string
	Resource  string
	ID        string
	Outcome   string
	ProjectID *string
	Before    any
	After     any
}

// AuditBatch records verified audit events in a single batch insert inside the
// mutation's transaction, without re-querying project_id.
func AuditBatch(ctx context.Context, tx pgx.Tx, r *http.Request, actor authz.Actor, items []AuditItem) error {
	if len(items) == 0 {
		return nil
	}
	source := auditSource(r)
	family := auditUserAgentFamily(r)
	userID, tokenID := actor.Subject()
	entries := make([]audit.Entry, len(items))
	for i, item := range items {
		entries[i] = audit.Entry{
			UserID:          userID,
			TokenID:         tokenID,
			Action:          item.Action,
			ResourceType:    item.Resource,
			ResourceID:      item.ID,
			Outcome:         item.Outcome,
			SourceIP:        source,
			UserAgentFamily: family,
			ProjectID:       item.ProjectID,
			Before:          item.Before,
			After:           item.After,
		}
	}
	return audit.InsertBatch(ctx, tx, entries)
}

func AuditForProject(ctx context.Context, tx pgx.Tx, r *http.Request, actor authz.Actor, action, resource, id, outcome string, projectID *string) error {
	return auditForProjectWithDiff(ctx, tx, r, actor, action, resource, id, outcome, projectID, nil, nil)
}

func auditForProjectWithDiff(ctx context.Context, tx pgx.Tx, r *http.Request, actor authz.Actor, action, resource, id, outcome string, projectID *string, before, after any) error {
	source := auditSource(r)
	family := auditUserAgentFamily(r)
	var resourceProjectID *string
	if projectID == nil && ids.Valid(id) {
		if err := tx.QueryRow(ctx, auditResourceProjectSQL, resource, id).Scan(&resourceProjectID); err != nil {
			return err
		}
	}
	userID, tokenID := actor.Subject()
	return audit.Insert(ctx, tx, audit.Entry{
		UserID: userID, TokenID: tokenID, Action: action, ResourceType: resource, ResourceID: id, Outcome: outcome,
		SourceIP: source, UserAgentFamily: family, ProjectID: cmp.Or(projectID, resourceProjectID),
		Before: before, After: after,
	})
}

// ConsumeRecent spends the recent authentication the principal's session
// holds for purpose and resource, refusing with 428 reauthentication_required
// unless the session reauthenticated for them within five minutes.
func (s *Server) ConsumeRecent(r *http.Request, tx pgx.Tx, p authz.Principal, purpose, resource string) error {
	if s.consumeRecent == nil {
		return errors.New("recent authentication consumer is not configured")
	}
	return s.consumeRecent(r.Context(), tx, s.auth.Digest(secrets.RecentAuthDigest, CookieValue(r, RecentCookie)), p.SessionID, purpose, resource)
}
