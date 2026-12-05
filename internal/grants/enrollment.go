package grants

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	SessionTTL = 10 * time.Minute
	maxSession = 16 << 10
	maxAddress = 8 << 10
)

type Enrollment struct {
	ID, ProviderID, SlotID  string
	ExpectedCredentialID    *string
	PluginDigest, ProfileID string
	StartedBy               string
	ExpiresAt               time.Time
	AuthorizationURL        string
	Device                  *abi.DeviceAuthorization
	Input                   string
	session                 string
	interval                time.Duration
}

func Start(ctx context.Context, host *plugins.Host, e Enrollment, options map[string]string, client *http.Client) (Enrollment, error) {
	var authorization abi.GrantAuthorization
	manifest, err := step(ctx, host, e, client, plugins.Call{Method: abi.MethodGrantStart, Params: abi.GrantStart{Profile: e.ProfileID, Options: options}}, &authorization)
	if err != nil {
		return e, failure(err)
	}
	if len(authorization.Session) > maxSession {
		return e, refused("its session state exceeds 16 KiB")
	}
	e.ID, e.ExpiresAt, e.session = ids.New(), time.Now().Add(SessionTTL), authorization.Session
	for _, profile := range manifest.Profiles {
		if profile.ID == e.ProfileID && profile.Grant != nil {
			e.Input = profile.Grant.Input
		}
	}
	switch {
	case e.Input == abi.GrantInputSecret && authorization.Device != nil:
		return e, refused("its profile continues with a pasted secret but it returned a device authorization")
	case authorization.Device != nil && authorization.URL == "":
		return e, e.authorizeDevice(manifest, *authorization.Device)
	case authorization.Device != nil || !approved(manifest, authorization.URL):
		return e, refused("it returned neither an authorization request at one of the plugin's approved origins nor a device authorization")
	}
	e.AuthorizationURL = authorization.URL
	return e, nil
}

func approved(manifest abi.Manifest, address string) bool {
	target, err := url.Parse(address)
	return len(address) <= maxAddress && err == nil && (target.Scheme == "https" || target.Scheme == "http") && slices.Contains(manifest.Origins, connectors.Origin(target))
}

func (e Enrollment) Save(ctx context.Context, tx pgx.Tx, store access.SecretStore) error {
	if err := store.Keys.Store(ctx, tx, store.Installation, e.ID, secrets.GrantEnrollment, []byte(e.session), &e.ExpiresAt); err != nil {
		return err
	}
	var interval *int64
	if e.Device != nil {
		interval = new(seconds(e.interval))
	}
	_, err := tx.Exec(ctx, `INSERT INTO olp.grant_enrollments(id,provider_id,slot_id,plugin_digest,profile_id,started_by,expires_at,poll_interval,poll_at,expected_credential_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8::integer,now()+$8::integer*interval '1 second',$9)`,
		e.ID, e.ProviderID, e.SlotID, e.PluginDigest, e.ProfileID, e.StartedBy, e.ExpiresAt, interval, e.ExpectedCredentialID)
	return err
}

func Claim(ctx context.Context, tx pgx.Tx, store access.SecretStore, providerID, id, principal string) (Enrollment, error) {
	e := Enrollment{ID: id, ProviderID: providerID, StartedBy: principal}
	err := tx.QueryRow(ctx, `UPDATE olp.grant_enrollments SET continued_at=now()
		WHERE id=$1 AND provider_id=$2 AND started_by=$3 AND continued_at IS NULL AND expires_at>now() AND poll_interval IS NULL
		RETURNING slot_id::text,plugin_digest,profile_id,expires_at,expected_credential_id::text`, id, providerID, principal).
		Scan(&e.SlotID, &e.PluginDigest, &e.ProfileID, &e.ExpiresAt, &e.ExpectedCredentialID)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, unavailable(ctx, tx, providerID, id, principal)
	}
	if err != nil {
		return e, err
	}
	session, err := store.Keys.Read(ctx, tx, store.Installation, id, secrets.GrantEnrollment)
	if err != nil {
		return e, err
	}
	e.session = string(session)
	return e, secrets.Delete(ctx, tx, secrets.GrantEnrollment, id)
}

func Cancel(ctx context.Context, tx pgx.Tx, providerID, id, principal string) error {
	tag, err := tx.Exec(ctx, "DELETE FROM olp.grant_enrollments WHERE id=$1 AND provider_id=$2 AND started_by=$3 AND continued_at IS NULL", id, providerID, principal)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return unavailable(ctx, tx, providerID, id, principal)
	}
	return secrets.Delete(ctx, tx, secrets.GrantEnrollment, id)
}

func CancelProviderPending(ctx context.Context, tx pgx.Tx, providerID string) error {
	return discardEnrollmentSecrets(ctx, tx, `DELETE FROM olp.grant_enrollments
		WHERE provider_id=$1 AND continued_at IS NULL AND outcome IS NULL RETURNING id::text`, providerID)
}

func DiscardSlotEnrollments(ctx context.Context, tx pgx.Tx, providerID, slotID string) error {
	return discardEnrollmentSecrets(ctx, tx, "SELECT id::text FROM olp.grant_enrollments WHERE slot_id=$1 AND provider_id=$2", slotID, providerID)
}

func DiscardEnrollmentsOutside(ctx context.Context, tx pgx.Tx, providerID string, retainedSlots []string) error {
	return discardEnrollmentSecrets(ctx, tx, "SELECT id::text FROM olp.grant_enrollments WHERE provider_id=$1 AND NOT (slot_id=ANY($2::uuid[]))", providerID, retainedSlots)
}

func DiscardProvider(ctx context.Context, tx pgx.Tx, providerID string) error {
	refreshTokens, err := returnedIDs(ctx, tx, `WITH removed AS (DELETE FROM olp.provider_grants g USING olp.provider_credentials c
		WHERE c.id=g.credential_id AND c.provider_id=$1 RETURNING g.refresh_token_id)
		SELECT refresh_token_id::text FROM removed WHERE refresh_token_id IS NOT NULL`, providerID)
	if err != nil {
		return err
	}
	if err := secrets.Delete(ctx, tx, secrets.ProviderGrantRefresh, refreshTokens...); err != nil {
		return err
	}
	return discardEnrollmentSecrets(ctx, tx, "SELECT id::text FROM olp.grant_enrollments WHERE provider_id=$1", providerID)
}

func discardEnrollmentSecrets(ctx context.Context, tx pgx.Tx, enrollmentIDsSQL string, args ...any) error {
	enrollmentIDs, err := returnedIDs(ctx, tx, enrollmentIDsSQL, args...)
	if err != nil {
		return err
	}
	return secrets.Delete(ctx, tx, secrets.GrantEnrollment, enrollmentIDs...)
}

func returnedIDs(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func unavailable(ctx context.Context, q database.Queryer, providerID, id, principal string) error {
	var continued, polled bool
	err := q.QueryRow(ctx, "SELECT continued_at IS NOT NULL, poll_interval IS NOT NULL FROM olp.grant_enrollments WHERE id=$1 AND provider_id=$2 AND started_by=$3", id, providerID, principal).Scan(&continued, &polled)
	switch {
	case err != nil:
		return err
	case continued:
		return problem.Fail(409, "grant_enrollment_used", "This grant enrollment was already continued, and a grant enrollment is continued once. Start another.")
	case polled:
		return pgx.ErrNoRows
	}
	return problem.Fail(410, "grant_enrollment_expired", "This grant enrollment expired. Start another, and paste back what the upstream returns within 10 minutes.")
}

func (e Enrollment) Complete(ctx context.Context, tx pgx.Tx, credentialID string) error {
	tag, err := tx.Exec(ctx, `UPDATE olp.grant_enrollments SET continued_at=coalesce(continued_at,now()),outcome='completed',credential_id=$2
		WHERE id=$1 AND outcome IS NULL AND (continued_at IS NULL)=(poll_interval IS NOT NULL)`, e.ID, credentialID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return secrets.Delete(ctx, tx, secrets.GrantEnrollment, e.ID)
}

func Exchange(ctx context.Context, host *plugins.Host, e Enrollment, input string, options map[string]string, client *http.Client) (abi.Grant, error) {
	var grant abi.Grant
	call := plugins.Call{
		Method:  abi.MethodGrantExchange,
		Params:  abi.GrantExchange{Profile: e.ProfileID, Options: options, Session: e.session, Input: input},
		Secrets: []string{e.session, input},
	}
	manifest, err := step(ctx, host, e, client, call, &grant)
	if err != nil {
		return grant, failure(err)
	}
	return grant, fits(manifest, e.ProfileID, &grant)
}

func fits(manifest abi.Manifest, profile string, grant *abi.Grant) error {
	i := slices.IndexFunc(manifest.Profiles, func(p abi.Profile) bool { return p.ID == profile })
	if i < 0 || manifest.Profiles[i].Grant == nil {
		return refused("the plugin declares no profile " + profile + " that authenticates with a grant")
	}
	if err := validate(manifest.Profiles[i].Grant, grant); err != nil {
		return refused(err.Error())
	}
	placed, err := connectors.NewPluginProfile("", manifest, profile)
	if err != nil {
		return err
	}
	if err = placed.PlacesGrant(grant.Facts); err != nil {
		return refused(err.Error())
	}
	return nil
}

func step(ctx context.Context, host *plugins.Host, e Enrollment, client *http.Client, call plugins.Call, result any) (abi.Manifest, error) {
	manifest, err := host.Manifest(ctx, e.PluginDigest)
	if err != nil {
		return manifest, err
	}
	call.HTTP = &plugins.HTTP{Origins: manifest.Origins, Client: client}
	return manifest, host.Call(ctx, e.PluginDigest, call, result)
}

func failure(err error) error {
	if reported, ok := errors.AsType[*abi.Error](err); ok {
		if reported.Code == abi.CodeStateMismatch {
			return problem.Fail(422, "grant_state_mismatch", "What was pasted back answers another sign-in than this grant enrollment's: "+reported.Message)
		}
		return problem.Fail(422, "grant_enrollment_failed", "The plugin could not enroll a grant ("+reported.Code+"): "+reported.Message)
	}
	return err
}

func refused(reason string) error {
	return problem.Fail(422, "grant_enrollment_failed", "The plugin's grant enrollment returned something OLP can't use: "+reason+".")
}

func PurgeExpiredEnrollments(ctx context.Context, tx pgx.Tx, before time.Time, limit int) (int64, error) {
	tag, err := tx.Exec(ctx, `WITH expired AS (
      SELECT ctid FROM olp.grant_enrollments WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.grant_enrollments target USING expired WHERE target.ctid = expired.ctid`, before, limit)
	return tag.RowsAffected(), err
}
