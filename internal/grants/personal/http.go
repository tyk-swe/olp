package personal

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
)

type authorizeRequest struct {
	Flow Flow `json:"flow"`
}
type completionRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

func (s *Server) authorize(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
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
	prepared, err := access.Run(s.access, r, func(tx pgx.Tx, principal authz.Principal) (preparedAuthorize, access.Event, error) {
		if principal.Kind != "user" {
			return preparedAuthorize{}, access.Event{}, problem.Forbidden()
		}
		prep, prepErr := s.grants.prepareAuthorizeTx(ctx, tx, id, principal.UserID(), input.Flow, redirect)
		if prepErr != nil {
			return preparedAuthorize{}, access.Event{}, prepErr
		}
		return prep, access.Event{Action: "mcp_grant_enrollment.authorize", Resource: "mcp_grant_enrollment", ID: id, Project: &prep.item.Binding.ProjectID}, nil
	})
	if err != nil {
		return httpkit.Reply{}, oauthProblem(err)
	}
	if input.Flow == AuthorizationCode {
		return httpkit.Detail(Authorization{State: Pending, AuthorizationURL: prepared.url}, ""), nil
	}
	device, deviceErr := s.grants.requestDeviceAuthorization(ctx, prepared.item, redirect)
	if deviceErr != nil {
		return httpkit.Reply{}, oauthProblem(errors.Join(deviceErr, s.finishFlow(r, id, prepared.item.Binding.ProjectID, enrollmentFailed)))
	}
	if _, err := access.Run(s.access, r, func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		return struct{}{}, access.Event{}, s.grants.saveDeviceTx(ctx, tx, prepared.item, device.deviceCode, device.challenge.ExpiresAt, device.interval)
	}); err != nil {
		return httpkit.Reply{}, oauthProblem(err)
	}
	return httpkit.Detail(Authorization{State: Pending, Device: &device.challenge}, ""), nil
}

func (s *Server) complete(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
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
	claimed, err := access.Run(s.access, r, func(tx pgx.Tx, principal authz.Principal) (claimedCompletion, access.Event, error) {
		if principal.Kind != "user" {
			return claimedCompletion{}, access.Event{}, problem.Forbidden()
		}
		c, claimErr := s.grants.claimCompleteTx(ctx, tx, id, principal.UserID(), input.State)
		return c, access.Event{}, claimErr
	})
	if err != nil {
		return httpkit.Reply{}, oauthProblem(err)
	}
	token, exchangeErr := s.grants.exchangeAuthorizationCode(ctx, claimed, input.Code)
	if exchangeErr != nil {
		return httpkit.Reply{}, oauthProblem(errors.Join(exchangeErr, s.finishFlow(r, id, claimed.item.Binding.ProjectID, enrollmentFailed)))
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := access.Run(s.access, r.WithContext(recordCtx), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		grantID, storeErr := s.grants.completeGrantTx(recordCtx, tx, claimed.item, claimed.attempt, token)
		if storeErr != nil {
			return struct{}{}, access.Event{}, storeErr
		}
		return struct{}{}, access.Event{Action: "mcp_grant.complete", Resource: "mcp_user_grant", ID: grantID, Project: &claimed.item.Binding.ProjectID}, nil
	}); err != nil {
		return httpkit.Reply{}, oauthProblem(err)
	}
	return httpkit.Detail(Authorization{State: Active}, ""), nil
}

func (s *Server) poll(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if p.Kind != "user" {
		return httpkit.Reply{}, problem.Forbidden()
	}
	id, err := httpkit.IDParam(r, "enrollment_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	claimed, err := access.Run(s.access, r, func(tx pgx.Tx, principal authz.Principal) (claimedPoll, access.Event, error) {
		if principal.Kind != "user" {
			return claimedPoll{}, access.Event{}, problem.Forbidden()
		}
		c, claimErr := s.grants.claimPollTx(ctx, tx, id, principal.UserID())
		return c, access.Event{}, claimErr
	})
	if err != nil {
		return httpkit.Reply{}, oauthProblem(err)
	}
	if claimed.done {
		return httpkit.Detail(claimed.reply, ""), nil
	}
	outcome := s.grants.pollDeviceToken(ctx, claimed)
	if outcome.token != nil {
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := access.Run(s.access, r.WithContext(recordCtx), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
			grantID, storeErr := s.grants.completeGrantTx(recordCtx, tx, claimed.item, claimed.attempt, outcome.token)
			if storeErr != nil {
				return struct{}{}, access.Event{}, storeErr
			}
			return struct{}{}, access.Event{Action: "mcp_grant.complete", Resource: "mcp_user_grant", ID: grantID, Project: &claimed.item.Binding.ProjectID}, nil
		}); err != nil {
			return httpkit.Reply{}, oauthProblem(err)
		}
		return httpkit.Detail(Authorization{State: Active}, ""), nil
	}
	if outcome.backoff > 0 {
		if _, err := access.Run(s.access, r, func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
			return struct{}{}, access.Event{}, backoffPollTx(ctx, tx, id, claimed.attempt, outcome.backoff)
		}); err != nil {
			return httpkit.Reply{}, oauthProblem(err)
		}
		return httpkit.Detail(Authorization{State: Pending}, ""), nil
	}
	endErr := s.finishFlow(r, id, claimed.item.Binding.ProjectID, outcome.terminal)
	if outcome.err != nil {
		return httpkit.Reply{}, oauthProblem(errors.Join(outcome.err, endErr))
	}
	if endErr != nil {
		return httpkit.Reply{}, oauthProblem(endErr)
	}
	return httpkit.Detail(Authorization{State: outcome.state}, ""), nil
}

func (s *Server) finishFlow(r *http.Request, id, projectID string, outcome enrollmentOutcome) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	_, err := access.Run(s.access, r.WithContext(recordCtx), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		if err := endFlowTx(recordCtx, tx, id, outcome); err != nil {
			return struct{}{}, access.Event{}, err
		}
		return struct{}{}, access.Event{Action: "mcp_grant_enrollment." + string(outcome), Resource: "mcp_grant_enrollment", ID: id, Project: &projectID, Failed: outcome == enrollmentFailed}, nil
	})
	return err
}
