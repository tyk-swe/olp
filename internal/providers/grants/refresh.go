package grants

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	refreshEvery       = 5 * time.Second
	maxRefreshLead     = 10 * time.Minute
	refreshBackoff     = 30 * time.Second
	maxRefreshBackoff  = 10 * time.Minute
	refreshTimeout     = time.Minute
	refreshesPerPass   = 100
	refreshConcurrency = 8
	maxRefreshFailure  = 1024
	storeAttempts      = 5
	storeTimeout       = 10 * time.Second
	storeBackoff       = 250 * time.Millisecond
	// Must exceed refresh + all store retries so an abandoned rotating-token attempt stays fenced until recovery.
	refreshAttemptLifetime = refreshTimeout + storeAttempts*storeTimeout + 10*time.Second
)

const refreshLockSeed = int64(0x4f4c505f47524e54)

var errAnotherAccount = errors.New("the refresh authorizes another account than the grant's")

var errRefreshInterrupted = errors.New("the previous refresh's outcome was lost; its refresh token cannot be reused")

var errRefreshNotClaimed = errors.New("the grant no longer accepts a refresh attempt")

type RefreshPlugin interface {
	RefreshGrant(ctx context.Context, digest string, refresh abi.GrantRefresh, client *http.Client, secrets []string) (abi.Grant, error)
}

type Refresher struct {
	Pool           *pgxpool.Pool
	Keys           *secrets.KeyRing
	Installation   string
	Plugins        RefreshPlugin
	Egress         *egress.Policy
	Log            *slog.Logger
	Concurrency    int
	RefreshTimeout time.Duration
}

func (r *Refresher) concurrency() int {
	if r.Concurrency > 0 {
		return r.Concurrency
	}
	return refreshConcurrency
}

func (r *Refresher) timeout() time.Duration {
	if r.RefreshTimeout > 0 {
		return r.RefreshTimeout
	}
	return refreshTimeout
}

func (r *Refresher) Run(ctx context.Context) {
	var health worker.Execer
	if r.Pool != nil {
		health = r.Pool
	}
	worker.Run(ctx, worker.Loop{
		Task:        worker.TaskGrantRefresh,
		Interval:    refreshEvery,
		Health:      health,
		Log:         r.Log,
		PassOutcome: r.Pass,
	})
}

func (r *Refresher) Pass(ctx context.Context) (worker.Outcome, bool) {
	due, err := r.due(ctx)
	if err != nil {
		r.Log.Warn("grants due a refresh could not be read", "error", err)
		return worker.OutcomeFailure, false
	}
	if len(due) == 0 {
		return worker.OutcomeSuccess, false
	}

	jobs := make(chan string, len(due))
	for _, credentialID := range due {
		jobs <- credentialID
	}
	close(jobs)

	var (
		progress atomic.Bool
		failed   atomic.Bool
		wg       sync.WaitGroup
	)
	for range min(r.concurrency(), len(due)) {
		wg.Go(func() {
			for credentialID := range jobs {
				if ctx.Err() != nil {
					return
				}
				refreshed, err := r.refresh(ctx, credentialID)
				if refreshed {
					progress.Store(true)
				}
				if err != nil {
					failed.Store(true)
					if ctx.Err() == nil {
						r.Log.Warn("grant refresh could not be recorded", "credential_id", credentialID, "error", err)
					}
				}
			}
		})
	}
	wg.Wait()
	if failed.Load() {
		return worker.OutcomeFailure, progress.Load()
	}
	return worker.OutcomeSuccess, progress.Load()
}

func (r *Refresher) due(ctx context.Context) ([]string, error) {
	rows, err := r.Pool.Query(ctx, `SELECT g.credential_id::text FROM olp.provider_grants g
		JOIN olp.provider_credentials c ON c.id=g.credential_id
		WHERE `+dueCondition+`
		ORDER BY g.refresh_at LIMIT $1`, refreshesPerPass)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

const using = `coalesce(
	(SELECT (v.connections->c.provider_id::text)::json
	 FROM olp.code_routes r JOIN olp.code_route_revisions v ON v.id=r.latest_revision_id
	 WHERE EXISTS (SELECT 1 FROM olp.code_accounts a WHERE a.credential_id=c.id
	   AND a.provider_id=c.provider_id AND a.principal=c.principal AND a.project_id=r.project_id)
	 AND v.connections->c.provider_id::text->>'profile_revision'=c.plugin_digest
	 AND v.connections->c.provider_id::text->>'profile_id'=c.profile_id
	 ORDER BY v.published_at DESC,v.id DESC LIMIT 1),
	(SELECT r.configuration FROM olp.providers p JOIN olp.provider_revisions r ON r.id=p.active_revision_id
		WHERE p.id=c.provider_id AND r.configuration->>'profile_revision'=c.plugin_digest AND r.configuration->>'profile_id'=c.profile_id
		AND r.slots @> jsonb_build_array(jsonb_build_object('credential_id',c.id))),
	(SELECT p.configuration FROM olp.providers p WHERE p.id=c.provider_id AND p.configuration->>'profile_revision'=c.plugin_digest AND p.configuration->>'profile_id'=c.profile_id
		AND (EXISTS (SELECT 1 FROM olp.provider_slots s WHERE s.provider_id=p.id AND s.credential_id=c.id)
		OR EXISTS (SELECT 1 FROM olp.code_accounts a WHERE a.credential_id=c.id
		  AND a.provider_id=c.provider_id AND a.principal=c.principal AND a.project_id=p.project_id))),
	(SELECT r.configuration FROM olp.provider_resources x
		JOIN olp.provider_revisions r ON r.id=x.provider_revision_id AND r.provider_id=x.provider_id
		WHERE x.provider_id=c.provider_id AND x.credential_id=c.id
 AND ((x.state<>'deleted' AND (x.expires_at IS NULL OR x.expires_at>now()))
 OR EXISTS(SELECT 1 FROM olp.retained_settlements rs WHERE rs.resource_id=x.id AND rs.state<>'closed'))
		AND r.configuration->>'profile_revision'=c.plugin_digest AND r.configuration->>'profile_id'=c.profile_id
		AND r.slots @> jsonb_build_array(jsonb_build_object('id',x.slot_id,'credential_id',c.id))
		ORDER BY x.created_at DESC,x.id DESC LIMIT 1))`

const dueCondition = `g.refresh_token_id IS NOT NULL AND c.revoked_at IS NULL
	AND (g.refresh_at<=now() OR g.refresh_attempt_id IS NULL AND ` + using + ` IS NULL)`

type dueGrant struct {
	credentialID, providerID, digest, profileID, principal string
	facts                                                  map[string]string
	refreshTokenID                                         string
	refreshAttemptID                                       *string
	failures                                               int
	configuration                                          refreshConfiguration
}

type refreshConfiguration struct {
	ProfileID string `json:"profile_id"`
	Options   struct {
		Network       *egress.ConnectionOptions `json:"network"`
		PluginOptions map[string]string         `json:"plugin_options"`
	} `json:"options"`
}

type preparedRefresh struct {
	token  string
	client *http.Client
}

func (r *Refresher) refresh(ctx context.Context, credentialID string) (bool, error) {
	// Phase 1: load state, retire/lapse if needed, read secrets, and atomically claim refresh_attempt_id.
	g, configuration, found, err := r.loadDue(ctx, credentialID)
	if !found || err != nil {
		return false, err
	}
	if configuration == nil {
		retired, err := r.endGrant(ctx, &g, retire)
		if retired {
			r.Log.Info("grant retired: no configuration uses it", "provider_id", g.providerID, "credential_id", g.credentialID)
		}
		return retired, err
	}
	if g.refreshAttemptID != nil {
		return true, r.fail(ctx, &g, errRefreshInterrupted)
	}
	g.configuration = *configuration
	prepared, err := r.prepare(ctx, &g)
	if err != nil {
		if errors.Is(err, errRefreshNotClaimed) {
			return false, nil
		}
		return true, r.recordFailure(ctx, &g, err)
	}

	// Phase 2: execute upstream refresh with no database connection held.
	grant, err := r.execute(ctx, &g, prepared)

	// Phase 3: persist refreshed tokens or record failure using short pooled transactions fenced by refresh_attempt_id.
	if err != nil {
		return true, r.recordFailure(ctx, &g, err)
	}
	return true, r.store(ctx, &g, grant)
}

func (r *Refresher) loadDue(ctx context.Context, credentialID string) (dueGrant, *refreshConfiguration, bool, error) {
	g := dueGrant{credentialID: credentialID}
	var configuration *refreshConfiguration
	err := r.Pool.QueryRow(ctx, `SELECT c.provider_id::text,c.plugin_digest,coalesce(c.profile_id,''),c.principal,c.grant_facts,g.refresh_token_id::text,g.refresh_failures,g.refresh_attempt_id::text,`+using+`
		FROM olp.provider_grants g JOIN olp.provider_credentials c ON c.id=g.credential_id
		WHERE g.credential_id=$1 AND `+dueCondition, credentialID).
		Scan(&g.providerID, &g.digest, &g.profileID, &g.principal, &g.facts, &g.refreshTokenID, &g.failures, &g.refreshAttemptID, &configuration)
	if errors.Is(err, pgx.ErrNoRows) {
		return dueGrant{}, nil, false, nil
	}
	if err != nil {
		return dueGrant{}, nil, false, err
	}
	return g, configuration, true, nil
}

func (r *Refresher) prepare(ctx context.Context, g *dueGrant) (preparedRefresh, error) {
	token, err := r.Keys.Read(ctx, r.Pool, r.Installation, g.refreshTokenID, secrets.ProviderGrantRefresh)
	if err != nil {
		return preparedRefresh{}, fmt.Errorf("the refresh token is unreadable: %w", err)
	}
	client, err := r.client(ctx, g)
	if err != nil {
		return preparedRefresh{}, err
	}
	// Atomically claim the grant with a durable refresh_attempt_id lease that
	// survives session loss and worker exit, and fences every completion.
	attemptID := ids.New()
	tag, err := r.Pool.Exec(ctx, `UPDATE olp.provider_grants SET refresh_attempt_id=$3,
		refresh_at=now()+$4*interval '1 second',updated_at=now()
		WHERE credential_id=$1 AND refresh_token_id=$2 AND refresh_attempt_id IS NULL`,
		g.credentialID, g.refreshTokenID, attemptID, int(refreshAttemptLifetime/time.Second))
	if err != nil {
		client.CloseIdleConnections()
		return preparedRefresh{}, err
	}
	if tag.RowsAffected() == 0 {
		client.CloseIdleConnections()
		return preparedRefresh{}, errRefreshNotClaimed
	}
	g.refreshAttemptID = &attemptID
	return preparedRefresh{token: string(token), client: client}, nil
}

func (r *Refresher) execute(ctx context.Context, g *dueGrant, prepared preparedRefresh) (abi.Grant, error) {
	defer prepared.client.CloseIdleConnections()
	step, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	grant, err := r.Plugins.RefreshGrant(step, g.digest, abi.GrantRefresh{
		Profile:      g.profileID,
		Options:      g.configuration.Options.PluginOptions,
		RefreshToken: prepared.token,
		Facts:        g.facts,
	}, prepared.client, []string{prepared.token})
	if err != nil {
		return grant, err
	}
	return grant, checkRefreshed(g, grant)
}

func (r *Refresher) recordFailure(ctx context.Context, g *dueGrant, failure error) error {
	// Keep known-unsent evidence even when shutdown cancelled dispatch,
	// so the token stays retryable. Ambiguous outcomes remain fenced.
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	return r.fail(record, g, failure)
}

func (r *Refresher) client(ctx context.Context, g *dueGrant) (*http.Client, error) {
	network := g.configuration.Options.Network
	var secret []byte
	if network != nil && network.CredentialID != "" {
		var err error
		if secret, err = release.ReadNetworkSecret(ctx, r.Pool, r.Keys, r.Installation, g.providerID, network.CredentialID); err != nil {
			return nil, fmt.Errorf("the provider's network credential is unavailable: %w", err)
		}
	}
	timeout := r.timeout()
	if profile := FingerprintProfile(g.profileID); profile != egress.ProfileDefault {
		return r.Egress.FingerprintClient(
			"grant:"+g.credentialID,
			egress.FingerprintConfig{Profile: profile},
			egress.WithConnectionOptions(network),
			egress.WithNetworkSecret(secret),
			egress.WithResponseHeaderTimeout(timeout),
		)
	}
	return r.Egress.ConnectionClient(network, secret, timeout)
}

func FingerprintProfile(profileID string) egress.FingerprintProfile {
	switch profileID {
	case "codex-subscription":
		return egress.ProfileChromeAuto
	case "claude-subscription":
		return egress.ProfileClaudeCodeNodeTLS
	default:
		return egress.ProfileDefault
	}
}

func checkRefreshed(g *dueGrant, grant abi.Grant) error {
	if err := validateTokens(grant); err != nil {
		return fmt.Errorf("the plugin's refresh returned something OLP can't use: %w", err)
	}
	switch {
	case grant.Principal != "" && grant.Principal != g.principal:
		return fmt.Errorf("%w: it observed another principal", errAnotherAccount)
	case len(grant.Facts) > 0 && !maps.Equal(grant.Facts, g.facts):
		return fmt.Errorf("%w: it reported other grant facts", errAnotherAccount)
	}
	return nil
}

// Outlasts pass cancellation so a spent rotating refresh token is not lost on shutdown.
func (r *Refresher) store(ctx context.Context, g *dueGrant, grant abi.Grant) error {
	ctx = context.WithoutCancel(ctx)
	served, err := json.Marshal(connectors.GrantCredential{PluginDigest: g.digest, ProfileID: g.profileID, AccessToken: grant.AccessToken, Facts: g.facts})
	if err != nil {
		return err
	}
	expires, refreshAt := scheduleForProfile(g.profileID, g.credentialID, time.Now(), grant.ExpiresIn, true)
	var generation int64
	for attempt, wait := 1, storeBackoff; ; attempt, wait = attempt+1, 2*wait {
		generation, err = r.write(ctx, g, served, grant.RefreshToken, expires, refreshAt)
		if err == nil || errors.Is(err, pgx.ErrNoRows) || attempt == storeAttempts {
			break
		}
		r.Log.Warn("refreshed grant not recorded yet", "provider_id", g.providerID, "credential_id", g.credentialID, "attempt", attempt, "error", err)
		time.Sleep(wait)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		r.Log.Info("grant ended during its refresh", "provider_id", g.providerID, "credential_id", g.credentialID)
		return nil
	case err != nil:
		r.Log.Error("refreshed grant lost: the upstream's new tokens were not recorded, so the grant will lapse after its attempt deadline",
			"provider_id", g.providerID, "credential_id", g.credentialID, "error", err)
		return err
	}
	r.Log.Info("grant refreshed", "provider_id", g.providerID, "credential_id", g.credentialID, "generation", generation)
	return nil
}

func (r *Refresher) write(ctx context.Context, g *dueGrant, served []byte, refreshToken string, expires, refreshAt *time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	var generation int64
	err := pgx.BeginFunc(ctx, r.Pool, func(tx pgx.Tx) error {
		if err := lockGrant(ctx, tx, g); err != nil {
			return err
		}
		if err := r.Keys.Store(ctx, tx, r.Installation, g.credentialID, secrets.ProviderCredential, served, nil); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `UPDATE olp.provider_grants SET generation=generation+1,expires_at=$3,refresh_at=$4,
			refresh_attempt_id=NULL,refresh_failures=0,refresh_failure=NULL,updated_at=now()
			WHERE credential_id=$1 AND refresh_token_id=$2 AND refresh_attempt_id=$5 RETURNING generation`,
			g.credentialID, g.refreshTokenID, expires, refreshAt, g.refreshAttemptID).Scan(&generation); err != nil {
			return err
		}
		if refreshToken == "" {
			return nil
		}
		return r.Keys.Store(ctx, tx, r.Installation, g.refreshTokenID, secrets.ProviderGrantRefresh, []byte(refreshToken), nil)
	})
	return generation, err
}

func retryableRefreshError(failure error) bool {
	if errors.Is(failure, plugins.ErrNotSent) {
		return true
	}
	reported, ok := errors.AsType[*abi.Error](failure)
	return ok && reported.Code == abi.CodeSlowDown
}

func (r *Refresher) fail(ctx context.Context, g *dueGrant, failure error) error {
	reason := clip(failure.Error(), maxRefreshFailure)
	if !permanent(failure) {
		if g.refreshAttemptID != nil && !retryableRefreshError(failure) {
			r.Log.Warn("grant refresh outcome unknown; its token stays fenced until the attempt deadline", "provider_id", g.providerID, "credential_id", g.credentialID, "reason", reason)
			_, err := r.Pool.Exec(ctx, `UPDATE olp.provider_grants SET refresh_failures=refresh_failures+1,refresh_failure=$3,updated_at=now()
				WHERE credential_id=$1 AND refresh_token_id=$2 AND refresh_attempt_id=$4`,
				g.credentialID, g.refreshTokenID, reason, g.refreshAttemptID)
			return err
		}
		retry := time.Now().Add(backoff(g.failures + 1))
		r.Log.Warn("grant refresh failed", "provider_id", g.providerID, "credential_id", g.credentialID, "retry_at", retry, "reason", reason)
		_, err := r.Pool.Exec(ctx, `UPDATE olp.provider_grants SET refresh_at=$3,refresh_attempt_id=NULL,
			refresh_failures=refresh_failures+1,refresh_failure=$4,updated_at=now()
			WHERE credential_id=$1 AND refresh_token_id=$2 AND refresh_attempt_id IS NOT DISTINCT FROM $5::uuid`,
			g.credentialID, g.refreshTokenID, retry, reason, g.refreshAttemptID)
		return err
	}
	lapsed, err := r.endGrant(ctx, g, func(ctx context.Context, tx pgx.Tx, g *dueGrant) (bool, error) { return lapse(ctx, tx, g, reason) })
	if lapsed {
		r.Log.Warn("grant lapsed", "provider_id", g.providerID, "credential_id", g.credentialID, "reason", reason)
	}
	return err
}

func lockGrant(ctx context.Context, tx pgx.Tx, g *dueGrant, extra ...database.Scope) error {
	scopes := []database.Scope{
		database.Root("providers", g.providerID, database.Exclusive),
		database.Root("plugins", g.digest, database.Shared),
		database.Publication(database.Shared),
	}
	if err := database.Acquire(ctx, tx, slices.Concat(scopes, extra)...); err != nil {
		return err
	}
	var provider string
	if err := tx.QueryRow(ctx, "SELECT provider_id::text FROM olp.provider_credentials WHERE id=$1 AND revoked_at IS NULL FOR UPDATE", g.credentialID).Scan(&provider); err != nil {
		return err
	}
	if provider != g.providerID {
		return errRefreshNotClaimed
	}
	return nil
}

func (r *Refresher) endGrant(ctx context.Context, g *dueGrant, end func(context.Context, pgx.Tx, *dueGrant) (bool, error)) (bool, error) {
	var done bool
	err := pgx.BeginFunc(ctx, r.Pool, func(tx pgx.Tx) (err error) {
		if err := lockGrant(ctx, tx, g, database.Authority(database.Exclusive)); err != nil {
			return err
		}
		done, err = end(ctx, tx, g)
		return err
	})
	return done && err == nil, err
}

func backoff(failures int) time.Duration {
	if failures > 10 {
		return maxRefreshBackoff
	}
	return min(refreshBackoff<<(failures-1), maxRefreshBackoff)
}

func schedule(now time.Time, expiresIn int64, refreshable bool) (expires, refresh *time.Time) {
	if expiresIn <= 0 {
		return nil, nil
	}
	lifetime := time.Duration(expiresIn) * time.Second
	expires = new(now.Add(lifetime))
	if refreshable {
		refresh = new(expires.Add(-min(lifetime/4, maxRefreshLead)))
	}
	return expires, refresh
}

func scheduleForProfile(profileID, credentialID string, now time.Time, expiresIn int64, refreshable bool) (expires, refresh *time.Time) {
	expires, refresh = schedule(now, expiresIn, refreshable)
	if refresh != nil && profileID == "codex-subscription" {
		refresh = jitterRefreshAt(credentialID, now, *refresh, expires)
	}
	return expires, refresh
}

func jitterRefreshAt(credentialID string, now, refreshAt time.Time, expires *time.Time) *time.Time {
	if expires == nil {
		return &refreshAt
	}
	lead := expires.Sub(refreshAt)
	if lead <= 0 {
		return &refreshAt
	}
	maxJitter := min(lead/5, 2*time.Minute)
	if maxJitter <= 0 {
		return &refreshAt
	}
	sum := sha256.Sum256([]byte("olp-grant-refresh-jitter\x00" + credentialID))
	raw := binary.BigEndian.Uint64(sum[:8])
	jitter := time.Duration(raw % uint64(maxJitter))
	candidate := refreshAt.Add(-jitter)
	if candidate.Before(now) {
		candidate = now
	}
	return &candidate
}

func clip(text string, limit int) string {
	text = strings.ToValidUTF8(text, "")
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
