package personal

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"golang.org/x/oauth2"
)

type StandingState string

const (
	Pending StandingState = "pending"
	Active  StandingState = "active"
	Expired StandingState = "expired"
	Revoked StandingState = "revoked"
	Denied  StandingState = "denied"
	Failed  StandingState = "failed"
)

type Flow string

const (
	AuthorizationCode Flow = "authorization_code"
	DeviceCode        Flow = "device_code"
)

type DeviceChallenge struct {
	VerificationURL string    `json:"verification_url"`
	UserCode        string    `json:"user_code"`
	Interval        int64     `json:"interval"`
	ExpiresAt       time.Time `json:"expires_at"`
}

type Authorization struct {
	State            StandingState    `json:"state"`
	AuthorizationURL string           `json:"authorization_url,omitempty"`
	Device           *DeviceChallenge `json:"device,omitempty"`
}

type flowSession struct {
	Verifier   string `json:"verifier,omitempty"`
	State      string `json:"state,omitempty"`
	Redirect   string `json:"redirect,omitempty"`
	DeviceCode string `json:"device_code,omitempty"`
}

type EnrollmentOutcome string

const (
	enrollmentCompleted EnrollmentOutcome = "completed"
	EnrollmentFailed    EnrollmentOutcome = "failed"
	enrollmentDenied    EnrollmentOutcome = "denied"
	enrollmentExpired   EnrollmentOutcome = "expired"
)

type flowRecord struct {
	Enrollment
	Flow      Flow
	SessionID *string
	AttemptID *string
	Interval  int64
	Outcome   EnrollmentOutcome
}

func readFlow(ctx context.Context, q database.Queryer, id, member string) (flowRecord, error) {
	var item flowRecord
	err := q.QueryRow(ctx, `SELECT id::text,binding,expires_at,claimed_by::text,coalesce(flow,''),session_secret_id::text,exchange_attempt_id::text,coalesce(poll_interval,0),coalesce(outcome,'') FROM olp.mcp_grant_enrollments WHERE id=$1 AND claimed_by=$2 AND expires_at>now() FOR UPDATE`, id, member).Scan(&item.ID, &item.Binding, &item.ExpiresAt, &item.ClaimedBy, &item.Flow, &item.SessionID, &item.AttemptID, &item.Interval, &item.Outcome)
	return item, err
}

type PreparedAuthorization struct {
	item    flowRecord
	session flowSession
	url     string
}

func (p PreparedAuthorization) ProjectID() string { return p.item.Binding.ProjectID }
func (p PreparedAuthorization) URL() string       { return p.url }

func (s *Store) PrepareAuthorizeTx(ctx context.Context, tx pgx.Tx, id, member string, flow Flow, redirect string) (PreparedAuthorization, error) {
	item, readErr := readFlow(ctx, tx, id, member)
	if readErr != nil {
		return PreparedAuthorization{}, readErr
	}
	if item.Binding.OAuth.EntraOBO != nil {
		return PreparedAuthorization{}, ErrRequired
	}
	if item.Flow != "" || item.Outcome != "" {
		return PreparedAuthorization{}, problem.Fail(409, "grant_enrollment_used", "This enrollment already started authorization.")
	}
	if _, bindingErr := liveBinding(ctx, tx, item.Binding); bindingErr != nil {
		return PreparedAuthorization{}, bindingErr
	}
	client, clientErr := s.oauthClient(ctx, item.Binding, redirect, "")
	if clientErr != nil {
		return PreparedAuthorization{}, clientErr
	}
	defer client.client.CloseIdleConnections()
	if flow != AuthorizationCode && flow != DeviceCode {
		return PreparedAuthorization{}, problem.Invalid("flow", "Use authorization_code or device_code.")
	}
	if flow == DeviceCode && item.Binding.OAuth.DeviceAuthorizationEndpoint == "" {
		return PreparedAuthorization{}, problem.Invalid("flow", "This server has no declared device authorization endpoint.")
	}
	session := flowSession{Verifier: oauth2.GenerateVerifier(), State: id + "." + oauth2.GenerateVerifier(), Redirect: redirect}
	secretID, sealErr := s.sealFlow(ctx, tx, item, flow, session)
	if sealErr != nil {
		return PreparedAuthorization{}, sealErr
	}
	changed, updateErr := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET flow=$2,session_secret_id=$3 WHERE id=$1 AND flow IS NULL`, id, flow, secretID)
	if updateErr != nil {
		return PreparedAuthorization{}, updateErr
	}
	if changed.RowsAffected() != 1 {
		return PreparedAuthorization{}, problem.Fail(409, "grant_enrollment_used", "This enrollment already started authorization.")
	}
	authURL := ""
	if flow == AuthorizationCode {
		authURL = client.config.AuthCodeURL(session.State, oauth2.S256ChallengeOption(session.Verifier), oauth2.SetAuthURLParam("audience", item.Binding.OAuth.Audience))
	}
	return PreparedAuthorization{item: item, session: session, url: authURL}, nil
}

type DeviceAuthorization struct {
	deviceCode string
	challenge  DeviceChallenge
	interval   time.Duration
}

func (d DeviceAuthorization) Challenge() DeviceChallenge { return d.challenge }

func (s *Store) RequestDeviceAuthorization(ctx context.Context, prepared PreparedAuthorization, redirect string) (DeviceAuthorization, error) {
	item := prepared.item
	client, clientErr := s.oauthClient(ctx, item.Binding, redirect, "")
	if clientErr != nil {
		return DeviceAuthorization{}, clientErr
	}
	defer client.client.CloseIdleConnections()
	device, deviceErr := client.config.DeviceAuth(client.context(ctx), oauth2.SetAuthURLParam("audience", item.Binding.OAuth.Audience))
	if deviceErr != nil {
		return DeviceAuthorization{}, errOAuth
	}
	if device.DeviceCode == "" || len(device.DeviceCode) > 16384 || device.UserCode == "" || len(device.UserCode) > 64 || strings.ContainsAny(device.UserCode, "\r\n\x00") || !device.Expiry.After(time.Now()) || device.Interval < 0 || device.Interval > 300 {
		return DeviceAuthorization{}, errOAuth
	}
	if verifyErr := s.verificationURL(item.Binding, device.VerificationURI); verifyErr != nil {
		return DeviceAuthorization{}, verifyErr
	}
	interval := grants.DevicePollInterval(time.Duration(device.Interval)*time.Second, false)
	expires := minTime(item.ExpiresAt, minTime(device.Expiry, time.Now().Add(grants.MaxDeviceTTL)))
	return DeviceAuthorization{
		deviceCode: device.DeviceCode,
		interval:   interval,
		challenge:  DeviceChallenge{VerificationURL: device.VerificationURI, UserCode: device.UserCode, Interval: int64(interval / time.Second), ExpiresAt: expires},
	}, nil
}

func (s *Store) Authorize(ctx context.Context, id, member string, flow Flow, redirect string) (Authorization, error) {
	var prepared PreparedAuthorization
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var prepErr error
		prepared, prepErr = s.PrepareAuthorizeTx(ctx, tx, id, member, flow, redirect)
		return prepErr
	}); err != nil {
		return Authorization{}, err
	}
	if flow == AuthorizationCode {
		return Authorization{State: Pending, AuthorizationURL: prepared.url}, nil
	}
	device, err := s.RequestDeviceAuthorization(ctx, prepared, redirect)
	if err != nil {
		return Authorization{}, errors.Join(err, s.endFlow(ctx, id, EnrollmentFailed))
	}
	if saveErr := s.saveDevice(ctx, prepared, device); saveErr != nil {
		return Authorization{}, saveErr
	}
	return Authorization{State: Pending, Device: &device.challenge}, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (s *Store) saveDevice(ctx context.Context, prepared PreparedAuthorization, device DeviceAuthorization) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.SaveDeviceTx(ctx, tx, prepared, device)
	})
}

func (s *Store) SaveDeviceTx(ctx context.Context, tx pgx.Tx, prepared PreparedAuthorization, device DeviceAuthorization) error {
	item, deviceCode, expires, interval := prepared.item, device.deviceCode, device.challenge.ExpiresAt, device.interval
	if _, err := liveBinding(ctx, tx, item.Binding); err != nil {
		return err
	}
	session, encodeErr := json.Marshal(flowSession{DeviceCode: deviceCode})
	if encodeErr != nil {
		return encodeErr
	}
	defer clear(session)
	id := ids.New()
	if err := s.keys.Store(ctx, tx, s.installation, id, secrets.MCPGrantEnrollment, session, &expires); err != nil {
		return err
	}
	tag, updateErr := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET session_secret_id=$2,expires_at=$3,poll_interval=$4,poll_at=now() WHERE id=$1 AND flow='device_code' AND session_secret_id IS NULL AND outcome IS NULL AND expires_at>now()`, item.ID, id, expires, int64(interval/time.Second))
	if updateErr != nil {
		return updateErr
	}
	if tag.RowsAffected() != 1 {
		return ErrRequired
	}
	return nil
}

func (s *Store) loadSession(ctx context.Context, q database.Queryer, item flowRecord) (flowSession, error) {
	if item.SessionID == nil {
		return flowSession{}, errOAuth
	}
	encoded, err := s.keys.Read(ctx, q, s.installation, *item.SessionID, secrets.MCPGrantEnrollment)
	if err != nil {
		return flowSession{}, err
	}
	defer clear(encoded)
	var session flowSession
	decodeErr := json.Unmarshal(encoded, &session)
	return session, decodeErr
}

type ClaimedCompletion struct {
	item    flowRecord
	session flowSession
	attempt string
}

func (c ClaimedCompletion) ProjectID() string { return c.item.Binding.ProjectID }

func (s *Store) CompleteAuthorizationTx(ctx context.Context, tx pgx.Tx, claimed ClaimedCompletion, token *oauth2.Token) (string, error) {
	return s.completeGrantTx(ctx, tx, claimed.item, claimed.attempt, token)
}

func (s *Store) ClaimCompleteTx(ctx context.Context, tx pgx.Tx, id, member, state string) (ClaimedCompletion, error) {
	item, readErr := readFlow(ctx, tx, id, member)
	if readErr != nil {
		return ClaimedCompletion{}, readErr
	}
	if item.Flow != AuthorizationCode || item.AttemptID != nil || item.Outcome != "" {
		return ClaimedCompletion{}, problem.Fail(409, "grant_enrollment_used", "This enrollment cannot exchange another code.")
	}
	session, sessionErr := s.loadSession(ctx, tx, item)
	if sessionErr != nil {
		return ClaimedCompletion{}, sessionErr
	}
	if subtle.ConstantTimeCompare([]byte(state), []byte(session.State)) != 1 {
		return ClaimedCompletion{}, problem.Invalid("state", "This callback belongs to another authorization.")
	}
	attempt := ids.New()
	tag, claimErr := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET exchange_attempt_id=$2 WHERE id=$1 AND exchange_attempt_id IS NULL AND outcome IS NULL`, id, attempt)
	if claimErr != nil {
		return ClaimedCompletion{}, claimErr
	}
	if tag.RowsAffected() != 1 {
		return ClaimedCompletion{}, problem.Fail(409, "grant_enrollment_used", "This authorization code was already exchanged.")
	}
	return ClaimedCompletion{item: item, session: session, attempt: attempt}, nil
}

func (s *Store) ExchangeAuthorizationCode(ctx context.Context, claimed ClaimedCompletion, code string) (*oauth2.Token, error) {
	client, clientErr := s.oauthClient(ctx, claimed.item.Binding, claimed.session.Redirect, "")
	if clientErr != nil {
		return nil, clientErr
	}
	defer client.client.CloseIdleConnections()
	token, exchangeErr := client.config.Exchange(client.context(ctx), code, oauth2.VerifierOption(claimed.session.Verifier))
	if exchangeErr != nil {
		return nil, errOAuth
	}
	return token, validToken(token)
}

func (s *Store) Complete(ctx context.Context, id, member, code, state string) (Authorization, error) {
	var claimed ClaimedCompletion
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var claimErr error
		claimed, claimErr = s.ClaimCompleteTx(ctx, tx, id, member, state)
		return claimErr
	}); err != nil {
		return Authorization{}, err
	}
	token, exchangeErr := s.ExchangeAuthorizationCode(ctx, claimed, code)
	if exchangeErr != nil {
		return Authorization{}, errors.Join(exchangeErr, s.endFlow(ctx, id, EnrollmentFailed))
	}
	if _, storeErr := s.completeGrant(ctx, claimed.item, claimed.attempt, token); storeErr != nil {
		return Authorization{}, storeErr
	}
	return Authorization{State: Active}, nil
}

func (s *Store) endFlow(ctx context.Context, id string, outcome EnrollmentOutcome) error {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := s.pool.Exec(record, `UPDATE olp.mcp_grant_enrollments SET outcome=$2 WHERE id=$1 AND outcome IS NULL`, id, outcome)
	return err
}

func EndFlowTx(ctx context.Context, tx pgx.Tx, id string, outcome EnrollmentOutcome) error {
	_, err := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET outcome=$2 WHERE id=$1 AND outcome IS NULL`, id, outcome)
	return err
}

func (s *Store) completeGrant(ctx context.Context, item flowRecord, attempt string, token *oauth2.Token) (string, error) {
	if err := validToken(token); err != nil {
		return "", errors.Join(err, s.endFlow(ctx, item.ID, EnrollmentFailed))
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var grantID string
	err := pgx.BeginFunc(record, s.pool, func(tx pgx.Tx) error {
		if err := database.Acquire(record, tx, database.Authority(database.Shared), database.Root("mcp_grant_enrollments", item.ID, database.Exclusive)); err != nil {
			return err
		}
		var txErr error
		grantID, txErr = s.completeGrantTx(record, tx, item, attempt, token)
		return txErr
	})
	return grantID, err
}

func (s *Store) completeGrantTx(ctx context.Context, tx pgx.Tx, item flowRecord, attempt string, token *oauth2.Token) (string, error) {
	if _, err := liveBinding(ctx, tx, item.Binding); err != nil {
		return "", err
	}
	tag, finishErr := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET outcome=$3 WHERE id=$1 AND exchange_attempt_id=$2 AND outcome IS NULL AND expires_at>now()`, item.ID, attempt, enrollmentCompleted)
	if finishErr != nil {
		return "", finishErr
	}
	if tag.RowsAffected() != 1 {
		return "", ErrRequired
	}
	accessID := ids.New()
	if err := s.keys.Store(ctx, tx, s.installation, accessID, item.Binding.accessPurpose(), []byte(token.AccessToken), nil); err != nil {
		return "", err
	}
	refreshID, refreshErr := s.storeRefresh(ctx, tx, item.Binding, token.RefreshToken)
	if refreshErr != nil {
		return "", refreshErr
	}
	grantID := ids.New()
	_, insertErr := tx.Exec(ctx, `INSERT INTO olp.mcp_user_grants(id,enrollment_id,server_id,agent_id,project_id,binding,binding_digest,member_id,access_secret_id,refresh_secret_id,expires_at) VALUES($1,$2,NULLIF($3,'')::uuid,NULLIF($4,'')::uuid,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT(binding_digest) DO UPDATE SET id=excluded.id,enrollment_id=excluded.enrollment_id,member_id=excluded.member_id,access_secret_id=excluded.access_secret_id,refresh_secret_id=excluded.refresh_secret_id,expires_at=excluded.expires_at,revoked_at=NULL,refresh_attempt_id=NULL,failure_code=NULL`, grantID, item.ID, item.Binding.ServerID, item.Binding.AgentID, item.Binding.ProjectID, item.Binding, item.Binding.Digest(), item.ClaimedBy, accessID, refreshID, token.Expiry)
	if insertErr != nil {
		return "", insertErr
	}
	if item.SessionID != nil {
		if _, err := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET session_secret_id=NULL WHERE id=$1`, item.ID); err != nil {
			return "", err
		}
		if err := secrets.Delete(ctx, tx, secrets.MCPGrantEnrollment, *item.SessionID); err != nil {
			return "", err
		}
	}
	return grantID, nil
}

func (s *Store) storeRefresh(ctx context.Context, tx pgx.Tx, binding Binding, token string) (*string, error) {
	if token == "" {
		return nil, nil
	}
	id := ids.New()
	if err := s.keys.Store(ctx, tx, s.installation, id, binding.refreshPurpose(), []byte(token), nil); err != nil {
		return nil, err
	}
	return &id, nil
}

func (s *Store) sealFlow(ctx context.Context, tx pgx.Tx, item flowRecord, flow Flow, session flowSession) (*string, error) {
	if flow != AuthorizationCode {
		return nil, nil
	}
	encoded, err := json.Marshal(session)
	if err != nil {
		return nil, err
	}
	defer clear(encoded)
	id := ids.New()
	if err := s.keys.Store(ctx, tx, s.installation, id, secrets.MCPGrantEnrollment, encoded, &item.ExpiresAt); err != nil {
		return nil, err
	}
	return &id, nil
}
