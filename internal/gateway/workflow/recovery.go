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
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/mcp"
)

type recoveryBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type recoveryResult struct {
	Content []recoveryBlock `json:"content"`
}

func validSessionID(id string) string {
	if !ids.Valid(id) {
		return ""
	}
	return id
}

func newDebitID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

func (e *Engine) recoverContent(ctx context.Context, host Host, authority keyauthority.Authority, callID string, arguments json.RawMessage) (json.RawMessage, error) {
	surface, err := guardrails.NativeSurface(host.Parsed().OIF().Document(), false)
	if err != nil || callID == "" || slices.Contains(host.RecoveryCalls(), callID) || slices.ContainsFunc(surface.Segments, func(segment guardrails.Segment) bool {
		return segment.Kind == guardrails.ToolResult && segment.ToolCallID == callID
	}) {
		return nil, &mcp.WorkflowError{Status: 400, Code: "invalid_tool_call", Message: "The recovery call identifier is invalid."}
	}
	var request struct {
		ID *int `json:"id"`
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	segments := host.RecoverySegments()
	if err := decoder.Decode(&request); err != nil || request.ID == nil || *request.ID < 0 || *request.ID >= len(segments) {
		return nil, &mcp.WorkflowError{Status: 400, Code: "invalid_tool_call", Message: "The recovery identifier is invalid."}
	}
	if err := decoder.Decode(new(struct{})); err != io.EOF {
		return nil, &mcp.WorkflowError{Status: 400, Code: "invalid_tool_call", Message: "The recovery identifier is invalid."}
	}
	route, snapshot := host.Route(), host.Snapshot()
	if authority.ProjectID == nil || route == nil || snapshot == nil {
		return nil, &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	wf := host.Workflow()
	runID, err := uuid.Parse(wf.RunID)
	if err != nil {
		return nil, err
	}
	recoveryID := func(ordinal int) string {
		return uuid.NewSHA1(runID, []byte("olp-recovery:"+strconv.Itoa(ordinal)+":"+callID)).String()
	}
	previousIDs := slices.Collect(func(yield func(string) bool) {
		for ordinal := 0; ordinal < wf.Ordinal; ordinal++ {
			if !yield(recoveryID(ordinal)) {
				return
			}
		}
	})
	settled, pending, err := e.Debits.PreviousRecovery(ctx, wf.RunID, authority.ID, previousIDs)
	if err != nil || pending {
		return nil, &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	if settled {
		host.AddRecoveryCall(callID)
		return json.Marshal(recoveryResult{Content: []recoveryBlock{{Type: "text", Text: segments[*request.ID].Text}}})
	}
	dispatchID := recoveryID(wf.Ordinal)
	if err := e.settleRecoveryDebit(ctx, host, authority, dispatchID); err != nil {
		return nil, err
	}
	host.AddRecoveryCall(callID)
	return json.Marshal(recoveryResult{Content: []recoveryBlock{{Type: "text", Text: segments[*request.ID].Text}}})
}

func (e *Engine) settleRecoveryDebit(ctx context.Context, host Host, authority keyauthority.Authority, dispatchID string) error {
	claimID, err := newDebitID()
	if err != nil {
		return err
	}
	stepID, err := newDebitID()
	if err != nil {
		return err
	}
	currency, err := e.Debits.Currency(ctx)
	if err != nil {
		return err
	}
	wf, route, snapshot := host.Workflow(), host.Route(), host.Snapshot()
	intent := debits.Intent{
		ID: dispatchID, APIKeyID: authority.ID, ProjectID: *authority.ProjectID,
		RunID: wf.RunID, StepID: stepID, Kind: debits.KindTool, ClaimID: claimID,
		Currency: currency, CostBound: "0", ChargeBound: "0", PreparedUntil: time.Now().Add(90 * time.Second),
		Affinity: debits.Affinity{ReleaseID: validSessionID(snapshot.Generation().ID), RevisionID: validSessionID(route.RevisionID), RouteRevisionID: validSessionID(route.RevisionID)},
	}
	boundaries := host.CostBoundaries(authority)
	if !boundaries.Resolved {
		return &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	state, err := e.Runs.Prepare(ctx, authority, intent, wf.Ordinal, boundaries.Owners())
	if err != nil || state != debits.Prepared {
		return &mcp.WorkflowError{Status: 503, Code: "tool_execution_unavailable", Message: "Recovery accounting is unavailable."}
	}
	if err := e.Debits.Admit(ctx, dispatchID, claimID, boundaries.Admissions()); err != nil {
		_ = e.Debits.ReleaseUndispatched(context.WithoutCancel(ctx), dispatchID, claimID)
		return err
	}
	if err := e.Debits.MarkDispatched(ctx, dispatchID, claimID); err != nil {
		return err
	}
	eventID, err := newDebitID()
	if err != nil {
		_ = e.Debits.MarkUnknown(context.WithoutCancel(ctx), dispatchID, claimID)
		return err
	}
	resultDigest := sha256.Sum256([]byte("recovery-result:" + dispatchID))
	evidenceDigest := sha256.Sum256([]byte("recovery-evidence:" + dispatchID))
	result := debits.Result{DispatchID: dispatchID, EventID: eventID, ResultDigest: resultDigest[:], EvidenceDigest: evidenceDigest[:], Cost: "0", Charge: "0", Final: true, Complete: true}
	if err := e.Debits.SettleTool(ctx, result); err != nil {
		_ = e.Debits.MarkUnknown(context.WithoutCancel(ctx), dispatchID, claimID)
		return err
	}
	return nil
}
