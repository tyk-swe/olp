package admin

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
)

type API struct {
	server *access.Server
}

func NewAPI(server *access.Server) *API { return &API{server: server} }

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/mcp-tool-calls", a.list)
	a.server.Route(mux, "GET /api/v1/mcp-tool-calls/{call_id}", a.get)
	a.server.Route(mux, "POST /api/v1/mcp-tool-calls/{call_id}/resolve", a.resolve)
}

func validateToolCallFilters(apiKeyID, toolsetID string) error {
	if apiKeyID != "" && !ids.Valid(apiKeyID) {
		return problem.Invalid("api_key_id", "Use a canonical UUID.")
	}
	if toolsetID != "" && !ids.Valid(toolsetID) {
		return problem.Invalid("toolset_id", "Use a canonical UUID.")
	}
	return nil
}

type ResolveOutcome string

const (
	ResolveSettled     ResolveOutcome = "settled"
	ResolveNotAccepted ResolveOutcome = "not_accepted"
)

func (o ResolveOutcome) status() accounting.Status { return accounting.Status(o) }

type resolveRequest struct {
	Outcome        ResolveOutcome `json:"outcome"`
	EvidenceDigest string         `json:"evidence_digest"`
	ObservedCost   *string        `json:"observed_cost"`
	ObservedCharge *string        `json:"observed_charge"`
}

var resolveAmountPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

func resolveAmount(raw *string, field string) (string, error) {
	if raw == nil || *raw == "" {
		return "0", nil
	}
	if !resolveAmountPattern.MatchString(*raw) {
		return "", problem.Invalid(field, "Use a non-negative decimal amount.")
	}
	return *raw, nil
}

func checkResolveBounds(call ToolCall, observedCost, observedCharge string) error {
	if !limits.WithinBound(call.CostBound, call.ObservedCost, observedCost) {
		return problem.Invalid("observed_cost", "The observed cost exceeds the held debit bound.")
	}
	if !limits.WithinBound(call.ChargeBound, call.ObservedCharge, observedCharge) {
		return problem.Invalid("observed_charge", "The observed charge exceeds the held debit bound.")
	}
	return nil
}

func validateResolveInput(outcome ResolveOutcome, evidenceDigest string) error {
	if outcome != ResolveSettled && outcome != ResolveNotAccepted {
		return problem.Invalid("outcome", "Use settled or not_accepted.")
	}
	if _, ok := accounting.ParseEvidenceDigest(evidenceDigest); !ok {
		return problem.Invalid("evidence_digest", "Use a lowercase SHA-256 hex digest of the reviewed evidence.")
	}
	return nil
}

func (a *API) resolve(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "call_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var request resolveRequest
	if err = httpkit.Decode(r, &request); err != nil {
		return httpkit.Reply{}, err
	}
	if err = validateResolveInput(request.Outcome, request.EvidenceDigest); err != nil {
		return httpkit.Reply{}, err
	}
	observedCost, err := resolveAmount(request.ObservedCost, "observed_cost")
	if err != nil {
		return httpkit.Reply{}, err
	}
	observedCharge, err := resolveAmount(request.ObservedCharge, "observed_charge")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if request.Outcome == ResolveNotAccepted && (!accounting.IsZeroAmount(observedCost) || !accounting.IsZeroAmount(observedCharge)) {
		return httpkit.Reply{}, problem.Invalid("observed_cost", "A not accepted finding requires zero observed amounts.")
	}
	evidence, _ := accounting.ParseEvidenceDigest(request.EvidenceDigest)
	ctx := r.Context()
	return access.Mutate(a.server, r, access.ProjectRow("mcp_tool_calls", id), request, func(tx pgx.Tx, p authz.Principal) (ToolCall, error) {
		call, err := loadToolCallForUpdate(ctx, tx, id)
		if err != nil {
			return ToolCall{}, err
		}
		return call, p.Project(&call.ProjectID, authz.Change)
	}, func(tx pgx.Tx, p authz.Principal, call ToolCall) (httpkit.Reply, access.Event, error) {
		if call.Status == request.Outcome.status() {
			stored, found, storedErr := storedResolutionEvidence(ctx, tx, call)
			if storedErr != nil {
				return httpkit.Reply{}, access.Event{}, storedErr
			}
			if found && bytes.Equal(stored, evidence) && limits.AmountEqual(call.ObservedCost, observedCost) && limits.AmountEqual(call.ObservedCharge, observedCharge) {
				return httpkit.Detail(call, call.ID), access.Event{}, nil
			}
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "debit_already_resolved", "This held debit was already resolved by different evidence.")
		}
		if call.Status != accounting.StatusOutcomeUnknown {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "tool_call_not_unknown", "Only a tool call with an unknown outcome can be resolved.")
		}
		if request.Outcome == ResolveSettled {
			if err := checkResolveBounds(call, observedCost, observedCharge); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		var settleErr error
		switch request.Outcome {
		case ResolveSettled:
			resultDigest := sha256.Sum256([]byte("olp:mcp-tool-resolution:" + call.DispatchID + ":" + request.EvidenceDigest))
			settleErr = debits.SettleToolTx(ctx, tx, debits.Result{
				DispatchID: call.DispatchID, ResultDigest: resultDigest[:], EvidenceDigest: evidence,
				EventID: call.ID, Cost: observedCost, Charge: observedCharge, Final: true, Complete: true,
				Unpriced: call.UnitPrice == nil,
			})
		case ResolveNotAccepted:
			settleErr = debits.ResolveNotAcceptedTx(ctx, tx, debits.NonAcceptanceProof{
				DispatchID: call.DispatchID, ActorID: p.UserID(), EvidenceDigest: evidence,
			})
		}
		if settleErr != nil {
			if errors.Is(settleErr, debits.ErrState) || errors.Is(settleErr, debits.ErrConflict) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(409, "debit_already_resolved", "This held debit was already resolved by different evidence.")
			}
			return httpkit.Reply{}, access.Event{}, settleErr
		}
		marked, err := markResolved(ctx, tx, call.ID, request.Outcome.status())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if !marked {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "debit_already_resolved", "This held debit was already resolved by different evidence.")
		}
		updated, err := loadToolCall(ctx, tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply := httpkit.Detail(updated, updated.ID)
		return reply, access.Event{Action: "mcp_tool_call.resolve", Resource: "mcp_tool_call", ID: call.ID, Project: &call.ProjectID}, nil
	})
}

func (a *API) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	key := r.URL.Query().Get("api_key_id")
	toolset := r.URL.Query().Get("toolset_id")
	if err := validateToolCallFilters(key, toolset); err != nil {
		return httpkit.Reply{}, err
	}
	project, err := p.ProjectFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	calls, err := listToolCalls(r.Context(), a.server.Pool, toolCallFilter{principal: p, page: page, apiKey: key, toolset: toolset, project: project})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(calls, page, func(call ToolCall) string { return call.ID }), nil
}

func (a *API) get(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "call_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	call, err := loadToolCall(r.Context(), a.server.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&call.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(call, call.ID), nil
}
