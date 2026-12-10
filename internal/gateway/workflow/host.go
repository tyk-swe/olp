package workflow

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type Host interface {
	RunModel(context.Context, *wire.Request, authority.Authority, func([]byte) error) Outcome
	RunDecision(context.Context, *routing.Route, authority.Authority, guardrails.TypeSafePolicy, []byte) ([]byte, *fault.Error)
	CheckAuthority(context.Context, *routing.Route, string) (*authority.Authority, *fault.Error)
	InspectInput(context.Context, oif.Document, bool) (oif.Document, []guardrails.Segment, error)
	RecordGuardrails([]guardrail.Evidence)
	CostBoundaries(authority.Authority) authority.CostBoundaries
	SettledCost() rates.Cost
	ModelCostKnown() bool
	Guardrails() *guardrails.Engine
	ResponseMCPContractCertified() bool
	CurrentRoute() *routing.Route
	TightenDeadline(time.Time)
}

type Recovery struct {
	Segments []guardrails.Segment
	Calls    []string
}

type Request struct {
	Family       wire.Format
	Parsed       *wire.Request
	Named        *routing.Route
	Snapshot     *routing.View
	Release      *release.Release
	Authority    authority.Authority
	Attribution  map[string]string
	AccountingID string
	StartedAt    time.Time
	Recovery     *Recovery
	RunLimits    limits.WorkflowBounds
	CallerLimits limits.WorkflowBounds
	Toolsets     []string
	State        *State
}

func DescribeReachable(ctx context.Context, tools ToolRunner, authority authority.Authority, rel *release.Release, route routing.Route, surface string, ready bool, now time.Time) *routing.WorkflowCapability {
	return mcp.DescribeReachableWorkflow(ctx, tools, authority, rel, route, surface, ready, now)
}
