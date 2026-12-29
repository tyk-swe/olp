package passthrough

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func (s surface) enter(w http.ResponseWriter, r *http.Request) (*kernel.Run, keyauthority.Authority, bool) {
	x := s.kernel.Entry.SessionCall(w, r, wire.Passthrough, "unary")
	if !s.kernel.Entry.Gate.Admit(r.Context()) {
		s.refuse(x, w, fault.Overloaded)
		return nil, keyauthority.Authority{}, false
	}
	authority, e := s.authorize(r, x)
	if e != nil {
		s.refuse(x, w, e)
		s.kernel.Entry.Gate.Release(r.Context())
		return nil, keyauthority.Authority{}, false
	}
	return x, authority, true
}

func (s surface) authorize(r *http.Request, x *kernel.Run) (keyauthority.Authority, *fault.Error) {
	authority, e := s.kernel.Entry.Gate.Authenticate(r, "inference")
	if e != nil {
		return authority, e
	}
	s.kernel.Entry.BindAuthority(x, authority)
	if e := x.RoutingControls(r, authority); e != nil {
		return authority, e
	}
	return authority, x.Caller.NoteAttribution(r, authority)
}

func (s surface) dispatch(ctx context.Context, attempt *kernel.BoundAttempt, method, upstream string, headers http.Header, body []byte) (*http.Response, *fault.Error) {
	req, err := http.NewRequestWithContext(ctx, method, upstream, bytes.NewReader(body))
	if err != nil {
		return nil, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider request could not be built.")
	}
	maps.Copy(req.Header, headers)
	client, fact, e := attempt.Begin(ctx, req, body)
	if e != nil {
		return nil, e
	}
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := direct.Do(req)
	if err != nil {
		return nil, s.transportFailure(ctx, fact, resp, err)
	}
	received := s.kernel.Entry.Now().Sub(fact.StartedAt)
	fact.FirstByte, fact.Status = &received, resp.StatusCode
	return resp, nil
}

func (s surface) failAttempt(x *kernel.Run, class string) {
	s.closeFact(x.Accounting.LastAttemptFact(), class, true)
}

func (s surface) closeFact(fact *events.AttemptFact, class string, evidence bool) {
	fact.Class, fact.Duration = class, s.kernel.Entry.Now().Sub(fact.StartedAt)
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

func (s surface) finish(ctx context.Context, x *kernel.Run, status int, readErr, copyErr error) {
	providerSuccess := readErr == nil && (status >= 200 && status < 300 || status == http.StatusNotModified)
	fact := x.Accounting.LastAttemptFact()
	s.classify(ctx, fact, status, readErr, providerSuccess)
	var class string
	if fact != nil {
		class = fact.Class
	}
	s.kernel.Settle.Finish(x, &kernel.Outcome{Committed: providerSuccess && copyErr == nil, Err: outcomeError(class, status, readErr, copyErr, providerSuccess)}, status)
}

func (s surface) classify(ctx context.Context, fact *events.AttemptFact, status int, readErr error, providerSuccess bool) {
	switch {
	case readErr != nil:
		s.closeFact(fact, timeoutOr(ctx, kernel.ClassProtocol), true)
	case providerSuccess:
		fact.Duration = s.kernel.Entry.Now().Sub(fact.StartedAt)
		fact.Class = kernel.ClassSuccess
		fact.ObserveUsage(&wire.Usage{}, true)
		fact.TokenlessUsage = true
		fact.RecordEvidence(false)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		s.closeFact(fact, kernel.ClassCredential, true)
	case status >= 500:
		s.closeFact(fact, kernel.ClassUpstreamServer, true)
	case status >= 400:
		s.closeFact(fact, kernel.ClassUpstreamClient, true)
	default:
		s.closeFact(fact, kernel.ClassProtocol, true)
	}
}

func outcomeError(class string, status int, readErr, copyErr error, providerSuccess bool) *fault.Error {
	if readErr != nil || copyErr != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider response could not be delivered.")
	}
	if !providerSuccess {
		return kernel.UpstreamError(kernel.NewAttemptFailure(kernel.AttemptFailureSpec{Class: class, Status: status}))
	}
	return nil
}
