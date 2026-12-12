package kernel

import (
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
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
	settle          *Settlement
	plan            *Planner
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
	defer s.settle.Finish(x, nil, e.Status)
	fault.WriteSurfaceError(w, e, surface)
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
