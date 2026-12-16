package workflow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type Host interface {
	RunModel(context.Context, *wire.Request, authority.Authority, func([]byte) error) Outcome
	RunDecision(context.Context, *routing.Route, authority.Authority, guardrails.TypeSafePolicy, []byte) ([]byte, *fault.Error)
	CheckAuthority(context.Context, *routing.Route, string) (*authority.Authority, *fault.Error)
	Inspection() guardeval.Inspection
	CostBoundaries(authority.Authority) authority.CostBoundaries
	Evidence() quota.Evidence
	CurrentRoute() *routing.Route
	TightenDeadline(time.Time)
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
	Controls     *mcp.WorkflowControls
	Token        string
	Approval     json.RawMessage
}
