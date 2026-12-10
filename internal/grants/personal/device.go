package personal

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/providers/grants"
)

type ClaimedPoll struct {
	done    bool
	reply   Authorization
	item    flowRecord
	session flowSession
	attempt string
}

func (c ClaimedPoll) ProjectID() string { return c.item.Binding.ProjectID }

func (c ClaimedPoll) Reply() (Authorization, bool) { return c.reply, c.done }

func (s *Store) ClaimPollTx(ctx context.Context, tx pgx.Tx, id, member string) (ClaimedPoll, error) {
	item, readErr := readFlow(ctx, tx, id, member)
	if readErr != nil {
		return ClaimedPoll{}, readErr
	}
	if item.Outcome == enrollmentCompleted {
		return ClaimedPoll{done: true, reply: Authorization{State: Active}}, nil
	}
	if item.Outcome != "" {
		return ClaimedPoll{done: true, reply: Authorization{State: StandingState(item.Outcome)}}, nil
	}
	if item.Flow != DeviceCode {
		return ClaimedPoll{}, problem.Invalid("enrollment_id", "This enrollment does not use device authorization.")
	}
	attempt := ids.New()
	tag, claimErr := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET poll_at=now()+$3::integer*interval '1 second',exchange_attempt_id=$2 WHERE id=$1 AND poll_at<=now() AND exchange_attempt_id IS NULL AND outcome IS NULL`, id, attempt, int64(grants.PollLease/time.Second))
	if claimErr != nil {
		return ClaimedPoll{}, claimErr
	}
	if tag.RowsAffected() != 1 {
		return ClaimedPoll{done: true, reply: Authorization{State: Pending}}, nil
	}
	session, sessionErr := s.loadSession(ctx, tx, item)
	if sessionErr != nil {
		return ClaimedPoll{}, sessionErr
	}
	if _, err := liveBinding(ctx, tx, item.Binding); err != nil {
		return ClaimedPoll{}, err
	}
	client, clientErr := newOAuthClient(s.egress, item.Binding, "", "")
	if clientErr != nil {
		return ClaimedPoll{}, problem.Fail(503, "grant_authorization_unavailable", "Personal authorization is unavailable. Try polling this enrollment again.")
	}
	client.client.CloseIdleConnections()
	return ClaimedPoll{item: item, session: session, attempt: attempt}, nil
}

type PollOutcome struct {
	token    *oauth2.Token
	backoff  time.Duration
	terminal EnrollmentOutcome
	state    StandingState
	err      error
}

func (o PollOutcome) HasToken() bool              { return o.token != nil }
func (o PollOutcome) ShouldBackOff() bool         { return o.backoff > 0 }
func (o PollOutcome) Terminal() EnrollmentOutcome { return o.terminal }
func (o PollOutcome) State() StandingState        { return o.state }
func (o PollOutcome) Err() error                  { return o.err }

func (s *Store) CompleteDeviceGrantTx(ctx context.Context, tx pgx.Tx, claimed ClaimedPoll, outcome PollOutcome) (string, error) {
	return s.completeGrantTx(ctx, tx, claimed.item, claimed.attempt, outcome.token)
}

func BackoffDevicePollTx(ctx context.Context, tx pgx.Tx, claimed ClaimedPoll, outcome PollOutcome) error {
	return backoffPollTx(ctx, tx, claimed.item.ID, claimed.attempt, outcome.backoff)
}

func (s *Store) PollDeviceToken(ctx context.Context, claimed ClaimedPoll) PollOutcome {
	client, clientErr := newOAuthClient(s.egress, claimed.item.Binding, "", "")
	if clientErr != nil {
		return PollOutcome{err: problem.Fail(503, "grant_authorization_unavailable", "Personal authorization is unavailable. Try polling this enrollment again.")}
	}
	defer client.client.CloseIdleConnections()
	token, pollErr := client.config.Exchange(client.context(ctx), "", oauth2.SetAuthURLParam("grant_type", "urn:ietf:params:oauth:grant-type:device_code"), oauth2.SetAuthURLParam("device_code", claimed.session.DeviceCode))
	if pollErr == nil {
		if err := validToken(token); err != nil {
			return PollOutcome{terminal: EnrollmentFailed, err: err}
		}
		return PollOutcome{token: token, state: Active}
	}
	if reported, ok := errors.AsType[*oauth2.RetrieveError](pollErr); ok {
		switch reported.ErrorCode {
		case "authorization_pending", "slow_down":
			interval := grants.DevicePollInterval(time.Duration(claimed.item.Interval)*time.Second, reported.ErrorCode == "slow_down")
			return PollOutcome{backoff: interval, state: Pending}
		case "access_denied":
			return PollOutcome{terminal: enrollmentDenied, state: Denied}
		case "expired_token":
			return PollOutcome{terminal: enrollmentExpired, state: Expired}
		}
	}
	return PollOutcome{terminal: EnrollmentFailed, err: errOAuth}
}

func backoffPollTx(ctx context.Context, tx pgx.Tx, id, attempt string, interval time.Duration) error {
	_, err := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET exchange_attempt_id=NULL,poll_interval=$3,poll_at=now()+$3::integer*interval '1 second' WHERE id=$1 AND exchange_attempt_id=$2 AND outcome IS NULL`, id, attempt, int64(interval/time.Second))
	return err
}

func (s *Store) Poll(ctx context.Context, id, member string) (Authorization, error) {
	var claimed ClaimedPoll
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var claimErr error
		claimed, claimErr = s.ClaimPollTx(ctx, tx, id, member)
		return claimErr
	}); err != nil {
		return Authorization{}, err
	}
	if claimed.done {
		return claimed.reply, nil
	}
	outcome := s.PollDeviceToken(ctx, claimed)
	if outcome.token != nil {
		if _, err := s.completeGrant(ctx, claimed.item, claimed.attempt, outcome.token); err != nil {
			return Authorization{}, err
		}
		return Authorization{State: Active}, nil
	}
	if outcome.backoff > 0 {
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			return BackoffDevicePollTx(ctx, tx, claimed, outcome)
		})
		return Authorization{State: Pending}, err
	}
	endErr := s.endFlow(ctx, id, outcome.terminal)
	if outcome.err != nil {
		return Authorization{}, errors.Join(outcome.err, endErr)
	}
	return Authorization{State: outcome.state}, endErr
}
