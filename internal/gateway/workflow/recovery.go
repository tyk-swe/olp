package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/mcp"
)

func (run *Run) InspectInput(ctx context.Context, inspection guardeval.Inspection, document oif.Document) (guardeval.Input, error) {
	if run == nil {
		return inspection.InspectInput(ctx, document, false, nil)
	}
	input, err := inspection.InspectInput(ctx, document, true, run.recoveryCalls)
	if len(input.Recovery) > 0 {
		run.recoverySegments = input.Recovery
	}
	return input, err
}

type recoveryBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type recoveryResult struct {
	Content []recoveryBlock `json:"content"`
}

func (run *Run) recoverContent(ctx context.Context, authority keyauthority.Authority, callID string, arguments json.RawMessage) (json.RawMessage, error) {
	surface, err := guardrails.NativeSurface(run.Parsed.OIF().Document(), false)
	if err != nil || callID == "" || slices.Contains(run.recoveryCalls, callID) || slices.ContainsFunc(surface.Segments, func(segment guardrails.Segment) bool {
		return segment.Kind == guardrails.ToolResult && segment.ToolCallID == callID
	}) {
		return nil, &mcp.WorkflowError{Status: 400, Code: "invalid_tool_call", Message: "The recovery call identifier is invalid."}
	}
	var request struct {
		ID *int `json:"id"`
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	segments := run.recoverySegments
	if err := decoder.Decode(&request); err != nil || request.ID == nil || *request.ID < 0 || *request.ID >= len(segments) {
		return nil, &mcp.WorkflowError{Status: 400, Code: "invalid_tool_call", Message: "The recovery identifier is invalid."}
	}
	if err := decoder.Decode(new(struct{})); err != io.EOF {
		return nil, &mcp.WorkflowError{Status: 400, Code: "invalid_tool_call", Message: "The recovery identifier is invalid."}
	}
	route, snapshot := run.host.CurrentRoute(), run.request.Snapshot
	if authority.ProjectID == nil || route == nil || snapshot == nil {
		return nil, &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	runID, err := uuid.Parse(run.id)
	if err != nil {
		return nil, err
	}
	recoveryID := func(ordinal int) string {
		return uuid.NewSHA1(runID, []byte("olp-recovery:"+strconv.Itoa(ordinal)+":"+callID)).String()
	}
	previousIDs := make([]string, run.ordinal)
	for ordinal := range previousIDs {
		previousIDs[ordinal] = recoveryID(ordinal)
	}
	settled, pending, err := run.engine.Ledger.PreviousRecovery(ctx, run.id, authority.ID, previousIDs)
	if err != nil || pending {
		return nil, &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	if !settled {
		if err := run.settleRecoveryDebit(ctx, authority, recoveryID(run.ordinal)); err != nil {
			return nil, err
		}
	}
	run.recoveryCalls = append(run.recoveryCalls, callID)
	return json.Marshal(recoveryResult{Content: []recoveryBlock{{Type: "text", Text: segments[*request.ID].Text}}})
}

func (run *Run) settleRecoveryDebit(ctx context.Context, authority keyauthority.Authority, dispatchID string) error {
	claimID, err := newDebitID()
	if err != nil {
		return err
	}
	stepID, err := newDebitID()
	if err != nil {
		return err
	}
	currency, err := run.engine.Ledger.Currency(ctx)
	if err != nil {
		return err
	}
	route, snapshot := run.host.CurrentRoute(), run.request.Snapshot
	intent := debits.Intent{
		ID: dispatchID, APIKeyID: authority.ID, ProjectID: *authority.ProjectID,
		RunID: run.id, StepID: stepID, Kind: debits.KindTool, ClaimID: claimID,
		Currency: currency, CostBound: "0", ChargeBound: "0", PreparedUntil: time.Now().Add(90 * time.Second),
		Affinity: debits.Affinity{ReleaseID: validSessionID(snapshot.Generation().ID), RevisionID: validSessionID(route.RevisionID), RouteRevisionID: validSessionID(route.RevisionID)},
	}
	boundaries := run.host.CostBoundaries(authority)
	if !boundaries.Resolved {
		return &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	state, err := run.engine.Runs.Prepare(ctx, authority, intent, run.ordinal, boundaries.Owners())
	if err != nil || state != debits.Prepared {
		return &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	if err := run.engine.Ledger.Admit(ctx, dispatchID, claimID, boundaries.Admissions()); err != nil {
		_ = run.engine.Ledger.ReleaseUndispatched(context.WithoutCancel(ctx), dispatchID, claimID)
		return err
	}
	if err := run.engine.Ledger.MarkDispatched(ctx, dispatchID, claimID); err != nil {
		return err
	}
	eventID, err := newDebitID()
	if err != nil {
		_ = run.engine.Ledger.MarkUnknown(context.WithoutCancel(ctx), dispatchID, claimID)
		return err
	}
	resultDigest := sha256.Sum256([]byte("recovery-result:" + dispatchID))
	evidenceDigest := sha256.Sum256([]byte("recovery-evidence:" + dispatchID))
	result := debits.Result{DispatchID: dispatchID, EventID: eventID, ResultDigest: resultDigest[:], EvidenceDigest: evidenceDigest[:], Cost: "0", Charge: "0", Final: true, Complete: true}
	if err := run.engine.Ledger.SettleTool(ctx, result); err != nil {
		_ = run.engine.Ledger.MarkUnknown(context.WithoutCancel(ctx), dispatchID, claimID)
		return err
	}
	return nil
}
