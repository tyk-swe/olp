package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/limits/fleet"
)

type fakeProviderRow struct {
	projectID *string
	err       error
}

func (r fakeProviderRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) == 1 {
		if ptr, ok := dest[0].(**string); ok {
			*ptr = r.projectID
			return nil
		}
	}
	return errors.New("unexpected scan target")
}

type fakeProviderQueryer struct {
	row fakeProviderRow
}

func (q fakeProviderQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query call")
}

func (q fakeProviderQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return q.row
}

type fakeFleetHealth struct {
	circuits        map[string]time.Time
	probes          map[string]fleet.ProbeResult
	publishErr      error
	clearErr        error
	publishedID     string
	publishedUntil  time.Time
	publishedCalls  int
	clearedProvider string
	clearedCalls    int
}

func (f *fakeFleetHealth) Circuits(context.Context, time.Time) (map[string]time.Time, error) {
	return f.circuits, nil
}

func (f *fakeFleetHealth) Probes(context.Context) (map[string]fleet.ProbeResult, error) {
	return f.probes, nil
}

func (f *fakeFleetHealth) PublishCircuit(_ context.Context, providerID string, until time.Time) error {
	f.publishedCalls++
	f.publishedID = providerID
	f.publishedUntil = until
	return f.publishErr
}

func (f *fakeFleetHealth) ClearProviderCooldowns(_ context.Context, providerID string, _ time.Time) error {
	f.clearedCalls++
	f.clearedProvider = providerID
	return f.clearErr
}

func newResetRequest(providerID string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/provider-health/"+providerID+"/reset-circuit", nil)
	req.SetPathValue("provider_id", providerID)
	return req
}

func TestResetProviderCircuit(t *testing.T) {
	t.Parallel()
	providerID := "11111111-1111-1111-1111-111111111111"
	projectID := "22222222-2222-2222-2222-222222222222"
	otherProjectID := "33333333-3333-3333-3333-333333333333"

	t.Run("resets open or closed circuit idempotently", func(t *testing.T) {
		fl := &fakeFleetHealth{}
		mgmt := &Management{
			Pool:  fakeProviderQueryer{row: fakeProviderRow{projectID: &projectID}},
			Fleet: fl,
		}
		principal := authz.Principal{AllProjects: true}
		reply, err := mgmt.resetProviderCircuit(newResetRequest(providerID), principal)
		if err != nil {
			t.Fatalf("resetProviderCircuit: %v", err)
		}
		if reply.Status != http.StatusOK {
			t.Fatalf("status = %d, want 200", reply.Status)
		}
		body, ok := reply.Body.(contract.ProviderCircuitResetResponse)
		if !ok {
			t.Fatalf("body type = %T, want ProviderCircuitResetResponse", reply.Body)
		}
		if body.ProviderId != uuid.MustParse(providerID) || !body.Reset {
			t.Fatalf("body = %+v, want provider_id=%s reset=true", body, providerID)
		}
		if fl.publishedCalls != 1 || fl.publishedID != providerID || !fl.publishedUntil.IsZero() {
			t.Fatalf("PublishCircuit calls=%d id=%s until=%v", fl.publishedCalls, fl.publishedID, fl.publishedUntil)
		}
		if fl.clearedCalls != 1 || fl.clearedProvider != providerID {
			t.Fatalf("ClearProviderCooldowns calls=%d id=%s", fl.clearedCalls, fl.clearedProvider)
		}
	})

	t.Run("rejects invalid provider UUID with 400", func(t *testing.T) {
		mgmt := &Management{
			Pool:  fakeProviderQueryer{},
			Fleet: &fakeFleetHealth{},
		}
		_, err := mgmt.resetProviderCircuit(newResetRequest("not-a-uuid"), authz.Principal{AllProjects: true})
		p, ok := httpkit.ProblemFor(err)
		if !ok || p.Status != http.StatusBadRequest {
			t.Fatalf("got problem=%+v (ok=%v), want 400", p, ok)
		}
	})

	t.Run("returns 404 when provider does not exist", func(t *testing.T) {
		mgmt := &Management{
			Pool:  fakeProviderQueryer{row: fakeProviderRow{err: pgx.ErrNoRows}},
			Fleet: &fakeFleetHealth{},
		}
		_, err := mgmt.resetProviderCircuit(newResetRequest(providerID), authz.Principal{AllProjects: true})
		p, ok := httpkit.ProblemFor(err)
		if !ok || p.Status != http.StatusNotFound {
			t.Fatalf("got problem=%+v (ok=%v), want 404", p, ok)
		}
	})

	t.Run("returns 404 when provider is outside assigned project scope", func(t *testing.T) {
		fl := &fakeFleetHealth{}
		mgmt := &Management{
			Pool:  fakeProviderQueryer{row: fakeProviderRow{projectID: &projectID}},
			Fleet: fl,
		}
		principal := authz.Principal{
			AllProjects: false,
			Projects:    map[string]string{otherProjectID: "manager"},
		}
		_, err := mgmt.resetProviderCircuit(newResetRequest(providerID), principal)
		p, ok := httpkit.ProblemFor(err)
		if !ok || p.Status != http.StatusNotFound {
			t.Fatalf("got problem=%+v (ok=%v), want 404", p, ok)
		}
		if fl.publishedCalls != 0 || fl.clearedCalls != 0 {
			t.Fatalf("fleet should not be called when access denied")
		}
	})

	t.Run("returns 403 when principal lacks project manager permission", func(t *testing.T) {
		fl := &fakeFleetHealth{}
		mgmt := &Management{
			Pool:  fakeProviderQueryer{row: fakeProviderRow{projectID: &projectID}},
			Fleet: fl,
		}
		principal := authz.Principal{
			AllProjects: false,
			Projects:    map[string]string{projectID: "member"},
		}
		_, err := mgmt.resetProviderCircuit(newResetRequest(providerID), principal)
		p, ok := httpkit.ProblemFor(err)
		if !ok || p.Status != http.StatusForbidden {
			t.Fatalf("got problem=%+v (ok=%v), want 403", p, ok)
		}
		if fl.publishedCalls != 0 || fl.clearedCalls != 0 {
			t.Fatalf("fleet should not be called when forbidden")
		}
	})

	t.Run("returns 503 when fleet is nil", func(t *testing.T) {
		mgmt := &Management{
			Pool:  fakeProviderQueryer{row: fakeProviderRow{projectID: &projectID}},
			Fleet: nil,
		}
		_, err := mgmt.resetProviderCircuit(newResetRequest(providerID), authz.Principal{AllProjects: true})
		p, ok := httpkit.ProblemFor(err)
		if !ok || p.Status != http.StatusServiceUnavailable {
			t.Fatalf("got problem=%+v (ok=%v), want 503", p, ok)
		}
	})

	t.Run("returns 503 when PublishCircuit fails", func(t *testing.T) {
		fl := &fakeFleetHealth{publishErr: errors.New("valkey down")}
		mgmt := &Management{
			Pool:  fakeProviderQueryer{row: fakeProviderRow{projectID: &projectID}},
			Fleet: fl,
		}
		_, err := mgmt.resetProviderCircuit(newResetRequest(providerID), authz.Principal{AllProjects: true})
		p, ok := httpkit.ProblemFor(err)
		if !ok || p.Status != http.StatusServiceUnavailable {
			t.Fatalf("got problem=%+v (ok=%v), want 503", p, ok)
		}
		if fl.clearedCalls != 0 {
			t.Fatalf("ClearProviderCooldowns should not be called after PublishCircuit failure")
		}
	})

	t.Run("returns 503 when ClearProviderCooldowns fails", func(t *testing.T) {
		fl := &fakeFleetHealth{clearErr: errors.New("valkey timeout")}
		mgmt := &Management{
			Pool:  fakeProviderQueryer{row: fakeProviderRow{projectID: &projectID}},
			Fleet: fl,
		}
		_, err := mgmt.resetProviderCircuit(newResetRequest(providerID), authz.Principal{AllProjects: true})
		p, ok := httpkit.ProblemFor(err)
		if !ok || p.Status != http.StatusServiceUnavailable {
			t.Fatalf("got problem=%+v (ok=%v), want 503", p, ok)
		}
	})
}
