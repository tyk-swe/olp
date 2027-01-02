package allowance

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	codepacing "github.com/tyk-swe/olp/internal/code/pacing"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/routing"
)

const ReadFreshFor = 5 * time.Minute

const (
	readEvery                = 15 * time.Second
	readTimeout              = 30 * time.Second
	readsPerPass             = 50
	allowanceLockID          = int64(0x4f4c505f414c5752)
	defaultRejectionCooldown = time.Minute
	maxRejectionCooldown     = 24 * time.Hour
	interAccountJitterMin    = 100 * time.Millisecond
	interAccountJitterMax    = 300 * time.Millisecond
)

type DueAccount struct {
	Account       code.Account
	Configuration routing.Configuration
}

type Store interface {
	DueAllowanceReads(ctx context.Context, now time.Time, limit int, qualifiedProfileIDs []string) ([]DueAccount, error)
	ObserveAllowance(ctx context.Context, account string, allowance code.Allowance) error
	ObserveHealth(ctx context.Context, accountID string, observation code.HealthObservation) error
	ObserveCooldownClass(ctx context.Context, accountID, model string, classification adapter.Classification, observedAt time.Time) error
	DeactivateAccount(ctx context.Context, accountID, reason string, observedAt time.Time) error
	InvalidateActiveAllowance(ctx context.Context, account string) error
	CompleteAllowanceRead(ctx context.Context, account string, readAt time.Time) error
}

type Authorizer interface {
	AuthorizeCode(ctx context.Context, cfg routing.Configuration, account code.Account, dispatch code.Dispatch) (code.Authorization, error)
}

type Locker interface {
	TryLock(ctx context.Context, key string, run func() (bool, error)) (bool, bool, error)
}

type Reader struct {
	Pool              *pgxpool.Pool
	Store             Store
	Authorizer        Authorizer
	CredentialRefused func(credentialID string, generation int64)
	Locker            Locker
	Egress            *egress.Policy
	TransportPool     *egress.ScopedTransportPool
	CodexPacer        *codepacing.CodexPacer
	NetworkSecret     func(ctx context.Context, providerID, credentialID string) ([]byte, error)
	Client            *http.Client
	Log               *slog.Logger
	Now               func() time.Time
	sleep             func(context.Context, time.Duration) error
	onEvictHost       func(scopeKey, host string)
	qualified         func(routing.Configuration) bool
}

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *Reader) locker() Locker {
	if r.Locker != nil {
		return r.Locker
	}
	return poolLocker{pool: r.Pool}
}

func Due(account code.Account, now time.Time) bool {
	if account.AllowanceReadRequestedAt != nil &&
		(account.AllowanceReadAt == nil || account.AllowanceReadRequestedAt.After(*account.AllowanceReadAt)) {
		return true
	}
	if account.AllowanceReadAt != nil && account.AllowanceReadAt.After(now.Add(-ReadFreshFor)) {
		return false
	}
	if account.Allowance == nil {
		return true
	}
	for _, window := range account.Allowance.Windows {
		if window.Evidence == code.AllowanceEvidenceActive && window.ObservedAt.After(now.Add(-ReadFreshFor)) {
			return false
		}
	}
	return true
}

func (r *Reader) Run(ctx context.Context) {
	var health worker.Execer
	if r.Pool != nil {
		health = r.Pool
	}
	worker.Run(ctx, worker.Loop{
		Task:        worker.TaskCodeAllowanceRead,
		Interval:    readEvery,
		Health:      health,
		Log:         r.Log,
		PassOutcome: r.Pass,
	})
}

func (r *Reader) Pass(ctx context.Context) (worker.Outcome, bool) {
	due, err := r.Store.DueAllowanceReads(ctx, r.now(), readsPerPass, adapter.QualifiedProfileIDs())
	if err != nil {
		r.Log.Warn("code accounts due an allowance read could not be read", "error", err)
		return worker.OutcomeFailure, false
	}
	progress := false
	attempted := 0
	for _, entry := range due {
		if !r.isQualified(entry.Configuration) {
			continue
		}
		if attempted > 0 {
			if err := r.wait(ctx, interAccountDelay()); err != nil {
				return worker.OutcomeFailure, progress
			}
		}
		ran, wrote, err := r.locker().TryLock(ctx, entry.Account.ID, func() (bool, error) {
			return r.read(ctx, entry)
		})
		if err != nil {
			if ctx.Err() == nil {
				r.Log.Warn("code allowance read could not be recorded", "account_id", entry.Account.ID, "error", err)
			}
			return worker.OutcomeFailure, progress
		}
		if ran {
			attempted++
		}
		progress = progress || ran && wrote
	}
	return worker.OutcomeSuccess, progress
}

var errAllowanceReadUnqualified = errors.New("allowance read is not qualified for this adapter")

func (r *Reader) isQualified(configuration routing.Configuration) bool {
	if r.qualified != nil {
		return r.qualified(configuration)
	}
	return qualifiedForActiveRead(configuration)
}

func qualifiedForActiveRead(configuration routing.Configuration) bool {
	signal, ok := adapter.AllowanceSignalForProfile(configuration.Kind, configuration.AuthMode, configuration.ProfileID)
	return ok && signal.ActiveQualified
}

func (r *Reader) read(ctx context.Context, entry DueAccount) (bool, error) {
	now := r.now()
	if !Due(entry.Account, now) {
		return false, nil
	}
	vendor, ok := adapter.ForConnection(entry.Configuration.Kind, entry.Configuration.AuthMode, entry.Configuration.ProfileID)
	if !ok {
		return false, nil
	}
	step, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	allowance, parsed, err := r.fetchForAdapter(step, vendor, entry, now)
	if errors.Is(err, errAllowanceReadUnqualified) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if parsed {
		if err := r.Store.ObserveAllowance(ctx, entry.Account.ID, allowance); err != nil {
			return false, err
		}
	} else if err := r.Store.InvalidateActiveAllowance(ctx, entry.Account.ID); err != nil {
		return false, err
	}
	if err := r.Store.CompleteAllowanceRead(ctx, entry.Account.ID, now); err != nil {
		return false, err
	}
	return parsed, nil
}

func (r *Reader) fetchForAdapter(ctx context.Context, vendor adapter.Vendor, entry DueAccount, now time.Time) (code.Allowance, bool, error) {
	switch vendor.Adapter {
	case code.AdapterCodex:
		return r.fetchCodex(ctx, vendor, entry, now)
	case code.AdapterMiniMaxPlan:
		return r.fetchMiniMax(ctx, vendor, entry, now)
	default:
		return code.Allowance{}, false, fmt.Errorf("%w: %s", errAllowanceReadUnqualified, vendor.Adapter)
	}
}

func (r *Reader) httpClient(ctx context.Context, entry DueAccount) (*http.Client, func(), error) {
	if r.Egress == nil {
		if r.Client == nil {
			return nil, nil, errors.New("allowance HTTP client is not configured")
		}
		return r.Client, func() {}, nil
	}
	var secret []byte
	if network := entry.Configuration.Options.Network; network != nil && network.CredentialID != "" {
		if r.NetworkSecret == nil {
			return nil, nil, errors.New("network credential reader is not configured")
		}
		resolved, err := r.NetworkSecret(ctx, entry.Account.ProviderID, network.CredentialID)
		if err != nil {
			return nil, nil, err
		}
		secret = resolved
	}
	if entry.Configuration.ProfileID == codex.ProfileID {
		scopeKey := accountScopeKey(entry.Account.ID)
		fp := egress.FingerprintConfig{Profile: egress.ProfileChromeAuto}
		opts := []egress.ClientOption{
			egress.WithConnectionOptions(entry.Configuration.Options.Network),
			egress.WithNetworkSecret(secret),
			egress.WithResponseHeaderTimeout(readTimeout),
		}
		if r.TransportPool != nil {
			client, err := r.TransportPool.Client(scopeKey, fp, opts...)
			if err != nil {
				return nil, nil, err
			}
			return client, func() {}, nil
		}
		client, err := r.Egress.FingerprintClient(scopeKey, fp, opts...)
		if err != nil {
			return nil, nil, err
		}
		return client, client.CloseIdleConnections, nil
	}
	client, err := r.Egress.EphemeralClient(entry.Configuration.Options.Network, secret, readTimeout)
	if err != nil {
		return nil, nil, err
	}
	return client, client.CloseIdleConnections, nil
}

type fetchResult struct {
	body       []byte
	status     int
	retryAfter string
	headers    http.Header
	ok         bool
}

func (r *Reader) fetchJSON(ctx context.Context, entry DueAccount, targetURL string, headers http.Header) fetchResult {
	client, cleanup, err := r.httpClient(ctx, entry)
	if err != nil {
		r.Log.Warn("code allowance read client unavailable", "account_id", entry.Account.ID, "error", err)
		return fetchResult{}
	}
	defer cleanup()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		r.Log.Warn("code allowance read request could not be built", "account_id", entry.Account.ID, "error", err)
		return fetchResult{}
	}
	request.Header = headers
	response, err := client.Do(request)
	if err != nil {
		r.Log.Warn("code allowance read failed", "account_id", entry.Account.ID, "error", err)
		return fetchResult{}
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxUsageBytes+1))
	res := fetchResult{
		status:     response.StatusCode,
		retryAfter: response.Header.Get("Retry-After"),
		headers:    response.Header,
	}
	if err == nil {
		res.body = body
	}
	if err != nil || response.StatusCode != http.StatusOK || len(body) > maxUsageBytes {
		r.Log.Warn("code allowance read returned no usable body", "account_id", entry.Account.ID, "status", response.StatusCode)
		return res
	}
	res.ok = true
	return res
}

func (r *Reader) handleRejection(ctx context.Context, vendor adapter.Vendor, endpoint adapter.Endpoint, targetURL string, entry DueAccount, auth code.Authorization, res fetchResult, now time.Time) error {
	if res.status < http.StatusBadRequest {
		return nil
	}
	if classification, matched := vendor.Classify(endpoint, res.status, res.body, res.headers, now); matched {
		if vendor.Adapter == code.AdapterCodex {
			classification = r.CodexPacer.EscalateCooldown(entry.Account.ID, classification, now)
		}
		if classification.EvictEdgePool {
			r.evictEdgeHost(entry.Account.ID, targetURL)
		}
		if classification.DeactivateCredential {
			return r.Store.DeactivateAccount(ctx, entry.Account.ID, cmp.Or(classification.Envelope, "account_deactivated"), now)
		}
		if classification.SuppressFallback {
			return nil
		}
		if classification.Scope == adapter.ScopeModel {
			classification.Scope = adapter.ScopeCredential
		}
		classification = adapter.WithCycleReset(classification, entry.Account.CycleAnchor, now)
		if classification.RetryAt.IsZero() {
			classification.RetryAt = rejectionRetryAt(res.retryAfter, now)
		}
		return r.Store.ObserveCooldownClass(ctx, entry.Account.ID, "", classification, now)
	}
	credID := cmp.Or(auth.CredentialID, entry.Account.CredentialID)
	retryAt := rejectionRetryAt(res.retryAfter, now)
	switch res.status {
	case http.StatusUnauthorized, http.StatusForbidden:
		if r.CredentialRefused != nil && credID != "" {
			r.CredentialRefused(credID, auth.GrantGeneration)
		}
		return r.Store.ObserveHealth(ctx, entry.Account.ID, code.HealthObservation{
			Status:     "unavailable",
			ObservedAt: now,
			RetryAt:    &retryAt,
		})
	case http.StatusTooManyRequests:
		if vendor.Adapter == code.AdapterCodex {
			r.CodexPacer.RecordThrottle(entry.Account.ID, now, retryAt)
		}
		return r.Store.ObserveHealth(ctx, entry.Account.ID, code.HealthObservation{
			Status:     "quota_limited",
			ObservedAt: now,
			RetryAt:    &retryAt,
		})
	default:
		return nil
	}
}

func rejectionRetryAt(retryAfter string, now time.Time) time.Time {
	if delay, ok := upstream.ParseRetryAfter(retryAfter, now); ok && delay > 0 {
		return now.Add(min(delay, maxRejectionCooldown))
	}
	return now.Add(defaultRejectionCooldown)
}

func accountScopeKey(accountID string) string {
	return "account:" + accountID
}

func targetHost(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func (r *Reader) evictEdgeHost(accountID, targetURL string) {
	if accountID == "" {
		return
	}
	host := targetHost(targetURL)
	if host == "" {
		return
	}
	scopeKey := accountScopeKey(accountID)
	if r.TransportPool != nil {
		r.TransportPool.EvictHost(scopeKey, host)
	}
	if r.onEvictHost != nil {
		r.onEvictHost(scopeKey, host)
	}
}

func interAccountDelay() time.Duration {
	return interAccountJitterMin + rand.N(interAccountJitterMax-interAccountJitterMin)
}

func (r *Reader) wait(ctx context.Context, d time.Duration) error {
	if r.sleep != nil {
		return r.sleep(ctx, d)
	}
	return sleepWithContext(ctx, d)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r *Reader) fetchCodex(ctx context.Context, vendor adapter.Vendor, entry DueAccount, now time.Time) (code.Allowance, bool, error) {
	auth, err := r.Authorizer.AuthorizeCode(ctx, entry.Configuration, entry.Account, code.Dispatch{
		Adapter: code.AdapterCodex, Protocol: code.ProtocolResponses, ClientPath: "responses",
	})
	if err != nil {
		r.Log.Warn("code allowance read authorization unavailable", "account_id", entry.Account.ID, "error", err)
		return code.Allowance{}, false, nil
	}
	if delay := r.CodexPacer.ReserveDelay(entry.Account.ID, r.now()); delay > 0 {
		if err := r.wait(ctx, delay); err != nil {
			return code.Allowance{}, false, err
		}
	}
	headers := auth.Headers.Clone()
	headers.Set("Accept", "application/json")
	headers.Set("User-Agent", code.CodexTUIUserAgentForAccount(cmp.Or(strings.TrimSpace(entry.Account.Principal), strings.TrimSpace(entry.Account.ID))))
	headers.Set("Originator", code.CodexTUIOriginator)
	res := r.fetchJSON(ctx, entry, UsageURL, headers)
	if !res.ok {
		endpoint, _ := vendor.Endpoint("responses")
		return code.Allowance{}, false, r.handleRejection(ctx, vendor, endpoint, UsageURL, entry, auth, res, now)
	}
	r.CodexPacer.RecordSuccess(entry.Account.ID, r.now())
	allowance, ok := ParseUsage(res.body, now)
	if !ok {
		r.Log.Warn("code allowance read response did not match the pinned usage schema", "account_id", entry.Account.ID)
		return code.Allowance{}, false, nil
	}
	return allowance, true, nil
}

func remainsURL(profileID string) (string, bool) {
	switch profileID {
	case plans.MiniMaxProfile:
		return RemainsURL, true
	case plans.MiniMaxCNProfile:
		return RemainsURLCN, true
	default:
		return "", false
	}
}

func (r *Reader) fetchMiniMax(ctx context.Context, vendor adapter.Vendor, entry DueAccount, now time.Time) (code.Allowance, bool, error) {
	targetURL, ok := remainsURL(entry.Configuration.ProfileID)
	if !ok {
		return code.Allowance{}, false, nil
	}
	auth, err := r.Authorizer.AuthorizeCode(ctx, entry.Configuration, entry.Account, code.Dispatch{
		Adapter: code.AdapterMiniMaxPlan, Protocol: code.ProtocolMessages, ClientPath: "v1/messages",
	})
	if err != nil {
		r.Log.Warn("code allowance read authorization unavailable", "account_id", entry.Account.ID, "error", err)
		return code.Allowance{}, false, nil
	}
	if auth.Headers.Get("Authorization") == "" {
		r.Log.Warn("code allowance read authorization has no bearer credential for the remains endpoint", "account_id", entry.Account.ID)
		return code.Allowance{}, false, nil
	}
	headers := auth.Headers.Clone()
	headers.Set("Accept", "application/json")
	headers.Set("User-Agent", code.ClaudeCLIUserAgent)
	res := r.fetchJSON(ctx, entry, targetURL, headers)
	if !res.ok {
		endpoint, _ := vendor.Endpoint("v1/messages")
		return code.Allowance{}, false, r.handleRejection(ctx, vendor, endpoint, targetURL, entry, auth, res, now)
	}
	allowance, parsed := ParseRemains(res.body, entry.Account.Models, now)
	if !parsed {
		r.Log.Warn("code allowance read response did not match the pinned remains schema", "account_id", entry.Account.ID)
		return code.Allowance{}, false, nil
	}
	return allowance, true, nil
}

type poolLocker struct{ pool *pgxpool.Pool }

func (l poolLocker) TryLock(ctx context.Context, key string, run func() (bool, error)) (bool, bool, error) {
	if l.pool == nil {
		return false, false, nil
	}
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return false, false, err
	}
	defer conn.Release()
	var held bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,$2))`, key, allowanceLockID).Scan(&held); err != nil || !held {
		return false, false, err
	}
	progress, runErr := run()
	_, unlockErr := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1,$2))`, key, allowanceLockID)
	if runErr != nil {
		return true, progress, runErr
	}
	return true, progress, unlockErr
}
