package kernel

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
)

func (s *Admission) EnterPrioritized(w http.ResponseWriter, r *http.Request, family wire.Format) (*Call, keyauthority.Authority, bool) {
	x := newCall(s.begin(w, r), family, callIdentity{actor: "api_key"}, callLineage{}, callWork{mode: "unary", callSemantics: readSemantics(r)})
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

func (s *Admission) prioritized(r *http.Request, x *Call) (keyauthority.Authority, *fault.Error) {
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
	x.preferences, x.priority = preferences, priority
	s.BindAuthority(x, authority)
	return authority, x.NoteAttribution(r, authority)
}

func (s *Admission) EnterCall(w http.ResponseWriter, r *http.Request, x *Call, requireProviderState bool, authenticate func(*http.Request) (keyauthority.Authority, *fault.Error)) (keyauthority.Authority, bool) {
	if !s.Gate.Admit(r.Context()) {
		s.Refuse(x, w, fault.Overloaded)
		return keyauthority.Authority{}, false
	}
	authority, e := authenticate(r)
	if e == nil {
		s.BindAuthority(x, authority)
		if requireProviderState && !authority.Policy.AllowProviderState {
			e = refs.ProviderStateForbidden()
		}
	}
	if e == nil {
		e = x.NoteAttribution(r, authority)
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

func (x *Call) NoteAttribution(r *http.Request, authority keyauthority.Authority) *fault.Error {
	var e *fault.Error
	x.attribution, e = ingress.ParseAttribution(r, authority)
	return e
}

func (x *Call) NoteAttributionValues(values []string, authority keyauthority.Authority) *fault.Error {
	var e *fault.Error
	x.attribution, e = ingress.ParseAttributionValues(values, authority)
	return e
}

func (s *Admission) Refuse(x *Call, w http.ResponseWriter, e *fault.Error) {
	s.RefuseOn(x, w, e, x.request.family.Surface())
}

func (s *Admission) RefuseOn(x *Call, w http.ResponseWriter, e *fault.Error, surface string) {
	x.Failure = e
	defer s.settle.Finish(x, nil, e.Status)
	fault.WriteSurfaceError(w, e, surface)
}

func (s *Admission) Enter(w http.ResponseWriter, r *http.Request, family wire.Format, resource bool, authenticate func(*http.Request) (keyauthority.Authority, *fault.Error)) (*Call, keyauthority.Authority, bool) {
	actor := "api_key"
	if resource {
		actor = "api_key_resource"
	}
	x := newCall(s.begin(w, r), family, callIdentity{actor: actor}, callLineage{}, callWork{mode: "unary"})
	authority, ok := s.EnterCall(w, r, x, false, authenticate)
	return x, authority, ok
}

func (s *Admission) SessionCall(w http.ResponseWriter, r *http.Request, family wire.Format, mode string) *Call {
	return newCall(s.begin(w, r), family, callIdentity{actor: "api_key"}, callLineage{}, callWork{mode: mode})
}
