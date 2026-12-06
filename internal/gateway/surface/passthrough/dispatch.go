package passthrough

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s surface) enter(w http.ResponseWriter, r *http.Request) (*kernel.Call, keyauthority.Authority, bool) {
	x := s.kernel.SessionCall(w, r, wire.Passthrough, "unary")
	if !s.kernel.Gate.Admit(r.Context()) {
		s.refuse(x, w, fault.Overloaded)
		return nil, keyauthority.Authority{}, false
	}
	authority, e := s.authorize(r, x)
	if e != nil {
		s.refuse(x, w, e)
		s.kernel.Gate.Release(r.Context())
		return nil, keyauthority.Authority{}, false
	}
	return x, authority, true
}

func (s surface) authorize(r *http.Request, x *kernel.Call) (keyauthority.Authority, *fault.Error) {
	authority, e := s.kernel.Gate.Authenticate(r, "inference")
	if e != nil {
		return authority, e
	}
	s.kernel.BindAuthority(x, authority)
	if e := x.RoutingControls(r, authority); e != nil {
		return authority, e
	}
	return authority, x.NoteAttribution(r, authority)
}

func (s surface) selectTarget(ctx context.Context, x *kernel.Call) (kernel.Pin, *fault.Error) {
	return s.kernel.SelectBoundTarget(ctx, x, routing.PassthroughOperation, "native", "unary")
}

func (s surface) gate(ctx context.Context, x *kernel.Call, p kernel.Pin, deadline time.Time) (kernel.Pin, *fault.Error) {
	return s.kernel.GateBoundPin(ctx, x, p, quota.CombinedDemand(max(kernel.ResourceEstimate, x.Estimate())), deadline)
}

func (s surface) settle(ctx context.Context, x *kernel.Call, p *kernel.Pin) {
	s.kernel.SettleBoundPin(ctx, x, p, quota.SettledAttemptTokens(x.LastAttemptFact(), max(kernel.ResourceEstimate, x.Estimate())))
}

func (s surface) dispatch(ctx context.Context, x *kernel.Call, p kernel.Pin, method, upstream string, headers http.Header, body []byte) (*http.Response, *fault.Error) {
	req, err := http.NewRequestWithContext(ctx, method, upstream, bytes.NewReader(body))
	if err != nil {
		return nil, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider request could not be built.")
	}
	maps.Copy(req.Header, headers)
	client, fact, e := s.kernel.BeginDirectAttempt(ctx, x, p, req, body)
	if e != nil {
		return nil, e
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, s.transportFailure(ctx, fact, resp, err)
	}
	received := s.kernel.Now().Sub(fact.StartedAt)
	fact.FirstByte, fact.Status = &received, resp.StatusCode
	return resp, nil
}

func (s surface) failAttempt(x *kernel.Call, class string) {
	s.closeFact(x.LastAttemptFact(), class, true)
}

func (s surface) closeFact(fact *events.AttemptFact, class string, evidence bool) {
	fact.Class, fact.Duration = class, s.kernel.Now().Sub(fact.StartedAt)
	fact.RecordEvidence(evidence)
}

func timeoutOr(ctx context.Context, class string) string {
	if ctx.Err() != nil {
		return kernel.ClassTimeout
	}
	return class
}

func (s surface) transportFailure(ctx context.Context, fact *events.AttemptFact, resp *http.Response, err error) *fault.Error {
	if resp != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 || errors.Is(err, egress.ErrRedirect) || strings.Contains(err.Error(), egress.ErrRedirect.Error()) {
		if resp != nil {
			fact.Status = resp.StatusCode
		}
		s.closeFact(fact, kernel.ClassProtocol, true)
		return fault.ServerError(http.StatusBadGateway, "passthrough_redirect_refused", "The provider redirect was refused.")
	}
	s.closeFact(fact, timeoutOr(ctx, kernel.ClassConnect), true)
	return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider could not complete the request.")
}

func (s surface) finish(ctx context.Context, x *kernel.Call, status int, readErr, copyErr error) {
	providerSuccess := readErr == nil && (status >= 200 && status < 300 || status == http.StatusNotModified)
	s.classify(ctx, x.LastAttemptFact(), status, readErr, providerSuccess)
	s.kernel.Finish(x, &kernel.Outcome{Committed: providerSuccess && copyErr == nil, Err: outcomeError(status, readErr, copyErr, providerSuccess)}, status)
}

func (s surface) classify(ctx context.Context, fact *events.AttemptFact, status int, readErr error, providerSuccess bool) {
	switch {
	case readErr != nil:
		s.closeFact(fact, timeoutOr(ctx, kernel.ClassProtocol), true)
	case providerSuccess:
		fact.Duration = s.kernel.Now().Sub(fact.StartedAt)
		fact.Class = kernel.ClassSuccess
		fact.ObserveUsage(&wire.Usage{}, true)
		fact.TokenlessUsage = true
		fact.RecordEvidence(false)
	case status >= 500:
		s.closeFact(fact, kernel.ClassUpstreamServer, true)
	case status >= 400:
		s.closeFact(fact, kernel.ClassUpstreamClient, true)
	default:
		s.closeFact(fact, kernel.ClassProtocol, true)
	}
}

func outcomeError(status int, readErr, copyErr error, providerSuccess bool) *fault.Error {
	if readErr != nil || copyErr != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider response could not be delivered.")
	}
	if !providerSuccess {
		return kernel.UpstreamError(&kernel.AttemptFailure{Status: status})
	}
	return nil
}
