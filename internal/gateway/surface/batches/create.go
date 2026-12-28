package batches

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s surface) create(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.CloudBatch, true)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	dialect, slug := r.PathValue("dialect"), strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader))
	route, e := batchRoute(x, authority, slug, s.kernel.Entry.Now())
	if e != nil {
		s.fail(x, w, e)
		return
	}
	body, e := s.pinned.ReadResourceBody(w, r)
	if e != nil {
		s.fail(x, w, e)
		return
	}
	var (
		p       *kernel.Pin
		adapter connectors.BatchAdapter
		input   request
	)
	s.pinned.RunState(r.Context(), resourcehttp.StateExec{
		Run: x, Authority: authority, Route: route,
		SelectPin: func(ctx context.Context) (*kernel.Pin, *fault.Error) {
			var err *fault.Error
			p, adapter, input, err = s.target(ctx, r, x, authority, route, body)
			return p, err
		},
		Refuse: func(err *fault.Error) { s.fail(x, w, err) },
	}, func(ctx context.Context) *fault.Error {
		source, err := ingress.ParseObjectRequest(body, oif.Limits{MaxBytes: int(s.kernel.Entry.Config.MaxBodyBytes)})
		if err != nil {
			return fault.InvalidRequest("invalid_json", "The request body must be one JSON object.", nil)
		}
		plan, err := planJob(p, adapter, input)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The cloud batch control-plane URL could not be resolved.")
		}
		submission, e := s.pinned.BeginBatch(ctx, s.kernel.Retained.BatchAccount(x, p), pinned.BatchIntent{
			ResourceID: plan.id, Kind: resources.KindCloudBatch, Adapter: adapter, Surface: batches.SurfaceNative,
			Operation: wire.LineGeneration, Window: plan.window, Submission: plan.submission,
			Source: source, Body: source.Bytes(), Effective: plan.body,
		})
		if e != nil {
			return e
		}
		result, exchange, e := s.pinned.SendBatch(ctx, x, p, plan.id, plan.endpoint, plan.body)
		if e != nil {
			return e
		}
		accepted, err := acceptedJob(adapter, result, s.kernel.Entry.Now())
		if err != nil {
			return s.pinned.BatchSubmissionUnknown(ctx, plan.id, "The cloud provider returned an invalid batch job; the job may have been accepted.")
		}
		job, err := upstream.DecodeCloudJob(adapter, accepted)
		if err != nil {
			return s.pinned.BatchSubmissionUnknown(ctx, plan.id, "The cloud provider returned an invalid batch job; the job may have been accepted.")
		}
		record := upstream.CloudRecord{
			Dialect: dialect, RouteModel: slug, UpstreamModel: p.Model,
			InputURI: input.InputURI, OutputURIPrefix: input.OutputURIPrefix, ProviderJob: accepted,
		}
		exchange.Complete(kernel.ClassSuccess)
		stored, e := s.pinned.ActivateBatch(ctx, submission, pinned.AcceptedBatch{UpstreamID: job.ID, State: string(job.Status), Metadata: kernel.MustJSON(record)})
		if e != nil {
			return e
		}
		s.kernel.Settle.WriteStateJSON(w, x, project(job, stored.ID, record), exchange)
		return nil
	})
}

func batchRoute(x *kernel.Run, authority keyauthority.Authority, slug string, now time.Time) (*routing.Route, *fault.Error) {
	if slug == "" {
		return nil, fault.InvalidRequest("missing_required_parameter", "X-OLP-Route must name a batch-enabled route.", nil)
	}
	route, suffix, ok := x.Snapshot().ResolveBoundRoute(slug)
	if !ok || !slices.Contains(route.Operations, "batch") {
		return nil, fault.NotFoundError("not_found", "No matching batch route exists.")
	}
	if !authority.Allows("inference", route.Slug, route.ProjectID, now) {
		return nil, fault.PermissionError("route_forbidden", "This API key is not allowed to use the model `"+route.Slug+"`.")
	}
	x.Plan.Leg.BindRoute(&route, suffix)
	return &route, nil
}

func (s surface) target(ctx context.Context, r *http.Request, x *kernel.Run, authority keyauthority.Authority, route *routing.Route, body []byte) (*kernel.Pin, connectors.BatchAdapter, request, *fault.Error) {
	dialect := r.PathValue("dialect")
	p, e := s.kernel.Retained.SelectPinSurface(ctx, x, route, "batch", "native", "unary", func(provider *routing.Provider, model string) bool {
		cfg := provider.Connector()
		return provider.ProfileID == dialect && cfg.Supports("batch", "native", "unary") && cfg.BatchStorage != nil
	})
	if e != nil {
		return nil, "", request{}, e
	}
	adapter, input, e := s.accepts(x, authority, p, route, dialect, body)
	if e != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		return nil, "", request{}, e
	}
	return p, adapter, input, nil
}

func (s surface) accepts(x *kernel.Run, authority keyauthority.Authority, p *kernel.Pin, route *routing.Route, dialect string, body []byte) (connectors.BatchAdapter, request, *fault.Error) {
	adapter, cloud := connectors.CloudBatchAdapter(dialect)
	if p.Provider.ProfileID != dialect || !cloud {
		return "", request{}, fault.NotFoundError("not_found", "No matching cloud batch dialect is available.")
	}
	if x.Plan.Strict() {
		return "", request{}, fault.PolicyUnavailable("target_capability", "Cloud batch jobs require a transformed route.")
	}
	input, e := validate(body, adapter, p.Provider.BatchStorage)
	if e != nil {
		return "", request{}, e
	}
	if e := s.kernel.Limits(x.AdmissionAuthority(authority), p, route); e != nil {
		return "", request{}, e
	}
	if e := x.GuardrailSurfaceGate(route); e != nil {
		return "", request{}, e
	}
	return adapter, input, nil
}
