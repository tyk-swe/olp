package kernel

import (
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/priority"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

type Admission struct {
	Quota           *quota.Admission
	Config          Config
	Gate            *ingress.Gate
	Now             func() time.Time
	Runtime         Runtime
	budgetAuthority BudgetAuthority
	counted         func(estimate.Family)
	observeOverlap  func(string, keyauthority.SecretOverlap, time.Time)
	plan            *Planner
	settle          *Settlement
}

func (s *Admission) EnterPrioritized(w http.ResponseWriter, r *http.Request, family wire.Format) (*Run, keyauthority.Authority, bool) {
	x := newRun(s.begin(w, r), family, Principal{actor: "api_key"}, lineage{}, initialPlan{mode: "unary", semantics: readSemantics(r)})
	if !s.Gate.AdmitLater(r.Context()) {
		s.Refuse(x, w, fault.Overloaded)
		return x, keyauthority.Authority{}, false
	}
	authority, e := s.prioritized(r, x)
	if e != nil {
		s.Gate.Release(r.Context())
		s.Refuse(x, w, e)
		return x, keyauthority.Authority{}, false
	}
	return x, authority, true
}

func (s *Admission) prioritized(r *http.Request, x *Run) (keyauthority.Authority, *fault.Error) {
	authority, e := s.authenticateInference(r)
	if e != nil {
		return keyauthority.Authority{}, e
	}
	preferences, priority, e := routingControls(r, authority.Policy)
	if e != nil {
		return keyauthority.Authority{}, e
	}
	if e := s.Gate.AwaitAdmission(r.Context(), priority); e != nil {
		return keyauthority.Authority{}, e
	}
	x.Plan.preferences, x.lineage.priority = preferences, priority
	s.BindAuthority(x, authority)
	return authority, x.Caller.NoteAttribution(r, authority)
}

func (s *Admission) enter(w http.ResponseWriter, r *http.Request, x *Run, requireProviderState bool, validate func(*http.Request) *fault.Error) (keyauthority.Authority, bool) {
	if !s.Gate.Admit(r.Context()) {
		s.Refuse(x, w, fault.Overloaded)
		return keyauthority.Authority{}, false
	}
	if validate != nil {
		if e := validate(r); e != nil {
			s.Gate.Release(r.Context())
			s.Refuse(x, w, e)
			return keyauthority.Authority{}, false
		}
	}
	authority, e := s.authenticateInference(r)
	if e == nil {
		s.BindAuthority(x, authority)
		if requireProviderState && !authority.Policy.AllowProviderState {
			e = refs.ProviderStateForbidden()
		}
	}
	if e == nil {
		e = x.Caller.NoteAttribution(r, authority)
	}
	if e != nil {
		s.Gate.Release(r.Context())
		s.Refuse(x, w, e)
		return keyauthority.Authority{}, false
	}
	return authority, true
}

func (s *Admission) authenticateInference(r *http.Request) (keyauthority.Authority, *fault.Error) {
	return s.Gate.Authenticate(r, "inference")
}

func (x *Principal) NoteAttribution(r *http.Request, authority keyauthority.Authority) *fault.Error {
	var e *fault.Error
	x.attribution, e = ingress.ParseAttribution(r, authority)
	return e
}

func (x *Principal) NoteAttributionValues(values []string, authority keyauthority.Authority) *fault.Error {
	var e *fault.Error
	x.attribution, e = ingress.ParseAttributionValues(values, authority)
	return e
}

func (s *Admission) Refuse(x *Run, w http.ResponseWriter, e *fault.Error) {
	s.RefuseOn(x, w, e, x.Identity.family.Surface())
}

func (s *Admission) RefuseOn(x *Run, w http.ResponseWriter, e *fault.Error, surface string) {
	x.Accounting.Failure = e
	defer s.settle.Finish(x, nil, e.SurfaceStatus(surface))
	x.WriteSurfaceError(w, e, surface)
}

func (s *Admission) Enter(w http.ResponseWriter, r *http.Request, family wire.Format, mode string, resource bool, validate func(*http.Request) *fault.Error) (*Run, keyauthority.Authority, bool) {
	actor := "api_key"
	if resource {
		actor = "api_key_resource"
	}
	x := newRun(s.begin(w, r), family, Principal{actor: actor}, lineage{}, initialPlan{mode: mode})
	authority, ok := s.enter(w, r, x, false, validate)
	return x, authority, ok
}

func (s *Admission) SessionCall(w http.ResponseWriter, r *http.Request, family wire.Format, mode string) *Run {
	return newRun(s.begin(w, r), family, Principal{actor: "api_key"}, lineage{}, initialPlan{mode: mode})
}

func (s *Admission) AuthenticateSession(r *http.Request, x *Run, token string, labels []string) (keyauthority.Authority, string, *fault.Error) {
	authority, e := s.Gate.AuthenticateRequest(r, token, "inference")
	if e != nil {
		return keyauthority.Authority{}, "", e
	}
	s.BindAuthority(x, authority)
	if e := x.Caller.NoteAttributionValues(labels, authority); e != nil {
		return keyauthority.Authority{}, "", e
	}
	return authority, token, nil
}

func (s *Admission) StateBegin(w http.ResponseWriter, r *http.Request, family wire.Format, requireProviderState bool) (*Run, keyauthority.Authority, bool) {
	x := newRun(s.begin(w, r), family, Principal{actor: "api_key"}, lineage{}, initialPlan{})
	authority, ok := s.enter(w, r, x, requireProviderState, nil)
	return x, authority, ok
}

func (s *Admission) EnterRetained(w http.ResponseWriter, r *http.Request, family wire.Format, requireProviderState bool, operation string, use pinned.Operation) (*Run, keyauthority.Authority, bool) {
	x := newRun(s.begin(w, r), family, Principal{actor: "api_key_resource"}, lineage{}, initialPlan{mode: "unary", retained: use, operation: operation})
	authority, ok := s.enter(w, r, x, requireProviderState, nil)
	return x, authority, ok
}

// BindAuthority attaches the authenticated caller's authority to x and pins
// its consumer rate card when the routing inputs are fresh. Stale inputs leave
// the request unpinned so accounting resolves the card at fact time.
func (s *Admission) BindAuthority(x *Run, authority keyauthority.Authority) {
	x.Caller.authority = authority
	x.Caller.authority.SecretOverlap = nil
	x.Caller.keyID, x.Plan.Leg.affinity = authority.ID, []byte(authority.ID)
	x.Caller.endUserDigest = authority.EndUserDigest
	x.Caller.budgetGroupID = authority.BudgetGroup.ID
	x.Accounting.responseMetadata = authority.Policy.ResponseMetadata
	if s.Runtime == nil {
		return
	}
	inputs := s.Runtime.RoutingInputs()
	x.Pricing.routingInputs = inputs
	if authority.ProjectID == nil || inputs == nil {
		return
	}
	revision, known := inputs.RateCardRevision(authority.ProjectID, s.Now())
	if !known {
		return
	}
	x.Pricing.cardPinned = true
	if revision != nil {
		x.Pricing.cardRev = revision
	}
}

func (s *Admission) observeAdmittedGeneration(x *Run, authority keyauthority.Authority) {
	if s.observeOverlap != nil && authority.SecretOverlap != nil {
		s.observeOverlap(authority.ID, *authority.SecretOverlap, x.Identity.startedAt)
	}
}

const routingHeader = "X-OLP-Routing"

// routingControls reads the routing header and resolves the request's
// admission class: the key's own priority unless the header asks for another
// within the key's ceiling. Asking above it is refused like any other budget
// increase.
func routingControls(r *http.Request, policy keyauthority.KeyPolicy) (*routing.Preferences, string, *fault.Error) {
	preferences, e := routingPreferences(r)
	if e != nil {
		return nil, "", e
	}
	if preferences == nil || preferences.Priority == nil {
		return preferences, policy.DefaultPriority(), nil
	}
	requestedPriority, ceiling := *preferences.Priority, policy.PriorityCeiling()
	if priority.Rank(requestedPriority) < priority.Rank(ceiling) {
		param := routingHeader
		return nil, "", fault.InvalidRequest("priority_increase_forbidden", "This API key may request priority "+ceiling+" at most.", &param)
	}
	return preferences, requestedPriority, nil
}

func routingPreferences(r *http.Request) (*routing.Preferences, *fault.Error) {
	values := r.Header.Values(routingHeader)
	if len(values) == 0 {
		return nil, nil
	}
	param := routingHeader
	p, err := routing.ParsePreferences([]byte(strings.TrimSpace(values[0])))
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", err.Error(), &param)
	}
	return p, nil
}
