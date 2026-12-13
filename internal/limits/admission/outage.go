package admission

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type OutagePolicy int

const (
	FailClosed OutagePolicy = iota
	FailOpen
)

func (p OutagePolicy) String() string {
	if p == FailOpen {
		return "fail_open"
	}
	return "fail_closed"
}

const outagePolicySetting = "limits.valkey_unavailable"

func LoadOutagePolicy(ctx context.Context, q database.Queryer) (OutagePolicy, error) {
	var value string
	if err := q.QueryRow(ctx, "SELECT value FROM olp.settings WHERE key=$1", outagePolicySetting).Scan(&value); err != nil {
		return FailClosed, err
	}
	switch value {
	case "fail_open":
		return FailOpen, nil
	case "fail_closed":
		return FailClosed, nil
	default:
		return FailClosed, fmt.Errorf("limits: setting %s holds unknown value %q", outagePolicySetting, value)
	}
}

// outagePollInterval is how often a replica re-reads the installation's choice
// of what an unreachable limiter does to traffic. Admission consults the policy
// on every request, so it is polled here instead of queried there, and an
// operator's change reaches every replica within one interval.
const outagePollInterval = 15 * time.Second

// OutagePolicyWatcher holds the OutagePolicy in force for this process.
type OutagePolicyWatcher struct {
	pool  *pgxpool.Pool
	log   *slog.Logger
	value atomic.Int32
}

// NewOutagePolicyWatcher reads the stored policy once, before any listener binds, so
// no request is ever admitted or refused under a guessed policy. A setting that
// is unreadable or holds a value this build does not understand stops startup
// rather than guessing which way the operator meant admission to fail.
func NewOutagePolicyWatcher(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) (*OutagePolicyWatcher, error) {
	p := &OutagePolicyWatcher{pool: pool, log: log}
	current, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	p.value.Store(int32(current))
	return p, nil
}

// read loads the stored policy, treating an installation that has not chosen
// one yet as the default. Setup writes the settings row, so a process that
// starts against a database nobody has set up must still hold the strict
// default rather than refuse to serve.
func (p *OutagePolicyWatcher) read(ctx context.Context) (OutagePolicy, error) {
	current, err := LoadOutagePolicy(ctx, p.pool)
	if errors.Is(err, pgx.ErrNoRows) {
		return FailClosed, nil
	}
	return current, err
}

// Policy is the policy in force right now, safe to call from every request.
func (p *OutagePolicyWatcher) Policy() OutagePolicy { return OutagePolicy(p.value.Load()) }

// Run keeps the policy current until ctx is cancelled. A poll that fails keeps
// the value already in force: an unreadable setting must never silently widen
// or narrow admission.
func (p *OutagePolicyWatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(outagePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		current, err := p.read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			p.log.Warn("valkey outage policy could not be read; keeping the policy in force",
				"policy", p.Policy(), "error", err)
			continue
		}
		if previous := p.Policy(); previous != current {
			p.value.Store(int32(current))
			p.log.Info("valkey outage policy changed", "previous", previous, "policy", current)
		}
	}
}
