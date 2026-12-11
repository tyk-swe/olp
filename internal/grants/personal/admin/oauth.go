package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/grants/personal"
)

type authorizeRequest struct {
	Flow personal.Flow `json:"flow"`
}
type completionRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

func (s *API) authorize(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if p.Kind != "user" {
		return httpkit.Reply{}, problem.Forbidden()
	}
	id, err := httpkit.IDParam(r, "enrollment_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input authorizeRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	redirect := strings.TrimRight(s.access.Origin, "/") + "/agents/grants"
	ctx := r.Context()
	prepared, err := access.Run(s.access, r, access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, principal authz.Principal) (personal.PreparedAuthorization, access.Event, error) {
		if principal.Kind != "user" {
			return personal.PreparedAuthorization{}, access.Event{}, problem.Forbidden()
		}
		prep, prepErr := s.grants.PrepareAuthorizeTx(ctx, tx, id, principal.UserID(), input.Flow, redirect)
		if prepErr != nil {
			return personal.PreparedAuthorization{}, access.Event{}, prepErr
		}
		projectID := prep.ProjectID()
		return prep, access.Event{Action: "mcp_grant_enrollment.authorize", Resource: "mcp_grant_enrollment", ID: id, Project: &projectID}, nil
	})
	if err != nil {
		return httpkit.Reply{}, personal.OAuthProblem(err)
	}
	if input.Flow == personal.AuthorizationCode {
		return httpkit.Detail(personal.Authorization{State: personal.Pending, AuthorizationURL: prepared.URL()}, ""), nil
	}
	device, deviceErr := s.grants.RequestDeviceAuthorization(ctx, prepared, redirect)
	if deviceErr != nil {
		return httpkit.Reply{}, personal.OAuthProblem(errors.Join(deviceErr, s.finishFlow(r, id, prepared.ProjectID(), personal.EnrollmentFailed)))
	}
	if _, err := access.Run(s.access, r, access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		return struct{}{}, access.Event{}, s.grants.SaveDeviceTx(ctx, tx, prepared, device)
	}); err != nil {
		return httpkit.Reply{}, personal.OAuthProblem(err)
	}
	challenge := device.Challenge()
	return httpkit.Detail(personal.Authorization{State: personal.Pending, Device: &challenge}, ""), nil
}

func (s *API) complete(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if p.Kind != "user" {
		return httpkit.Reply{}, problem.Forbidden()
	}
	id, err := httpkit.IDParam(r, "enrollment_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input completionRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Code == "" || len(input.Code) > 8192 || input.State == "" || len(input.State) > 256 {
		return httpkit.Reply{}, problem.Invalid("code", "Use the code and state from the authorization callback.")
	}
	ctx := r.Context()
	claimed, err := access.Run(s.access, r, access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, principal authz.Principal) (personal.ClaimedCompletion, access.Event, error) {
		if principal.Kind != "user" {
			return personal.ClaimedCompletion{}, access.Event{}, problem.Forbidden()
		}
		c, claimErr := s.grants.ClaimCompleteTx(ctx, tx, id, principal.UserID(), input.State)
		return c, access.Event{}, claimErr
	})
	if err != nil {
		return httpkit.Reply{}, personal.OAuthProblem(err)
	}
	token, exchangeErr := s.grants.ExchangeAuthorizationCode(ctx, claimed, input.Code)
	if exchangeErr != nil {
		return httpkit.Reply{}, personal.OAuthProblem(errors.Join(exchangeErr, s.finishFlow(r, id, claimed.ProjectID(), personal.EnrollmentFailed)))
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := access.Run(s.access, r.WithContext(recordCtx), access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		grantID, storeErr := s.grants.CompleteAuthorizationTx(recordCtx, tx, claimed, token)
		if storeErr != nil {
			return struct{}{}, access.Event{}, storeErr
		}
		projectID := claimed.ProjectID()
		return struct{}{}, access.Event{Action: "mcp_grant.complete", Resource: "mcp_user_grant", ID: grantID, Project: &projectID}, nil
	}); err != nil {
		return httpkit.Reply{}, personal.OAuthProblem(err)
	}
	return httpkit.Detail(personal.Authorization{State: personal.Active}, ""), nil
}

func (s *API) poll(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if p.Kind != "user" {
		return httpkit.Reply{}, problem.Forbidden()
	}
	id, err := httpkit.IDParam(r, "enrollment_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	claimed, err := access.Run(s.access, r, access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, principal authz.Principal) (personal.ClaimedPoll, access.Event, error) {
		if principal.Kind != "user" {
			return personal.ClaimedPoll{}, access.Event{}, problem.Forbidden()
		}
		c, claimErr := s.grants.ClaimPollTx(ctx, tx, id, principal.UserID())
		return c, access.Event{}, claimErr
	})
	if err != nil {
		return httpkit.Reply{}, personal.OAuthProblem(err)
	}
	if reply, done := claimed.Reply(); done {
		return httpkit.Detail(reply, ""), nil
	}
	outcome := s.grants.PollDeviceToken(ctx, claimed)
	if outcome.HasToken() {
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := access.Run(s.access, r.WithContext(recordCtx), access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
			grantID, storeErr := s.grants.CompleteDeviceGrantTx(recordCtx, tx, claimed, outcome)
			if storeErr != nil {
				return struct{}{}, access.Event{}, storeErr
			}
			projectID := claimed.ProjectID()
			return struct{}{}, access.Event{Action: "mcp_grant.complete", Resource: "mcp_user_grant", ID: grantID, Project: &projectID}, nil
		}); err != nil {
			return httpkit.Reply{}, personal.OAuthProblem(err)
		}
		return httpkit.Detail(personal.Authorization{State: personal.Active}, ""), nil
	}
	if outcome.ShouldBackOff() {
		if _, err := access.Run(s.access, r, access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
			return struct{}{}, access.Event{}, personal.BackoffDevicePollTx(ctx, tx, claimed, outcome)
		}); err != nil {
			return httpkit.Reply{}, personal.OAuthProblem(err)
		}
		return httpkit.Detail(personal.Authorization{State: personal.Pending}, ""), nil
	}
	endErr := s.finishFlow(r, id, claimed.ProjectID(), outcome.Terminal())
	if err := outcome.Err(); err != nil {
		return httpkit.Reply{}, personal.OAuthProblem(errors.Join(err, endErr))
	}
	if endErr != nil {
		return httpkit.Reply{}, personal.OAuthProblem(endErr)
	}
	return httpkit.Detail(personal.Authorization{State: outcome.State()}, ""), nil
}

func (s *API) finishFlow(r *http.Request, id, projectID string, outcome personal.EnrollmentOutcome) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	_, err := access.Run(s.access, r.WithContext(recordCtx), access.ProjectRow("mcp_grant_enrollments", id), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		if err := personal.EndFlowTx(recordCtx, tx, id, outcome); err != nil {
			return struct{}{}, access.Event{}, err
		}
		return struct{}{}, access.Event{Action: "mcp_grant_enrollment." + string(outcome), Resource: "mcp_grant_enrollment", ID: id, Project: &projectID, Failed: outcome == personal.EnrollmentFailed}, nil
	})
	return err
}
