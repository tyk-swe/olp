package guardrails

import (
	"context"
	"errors"
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

type surface struct{ kernel *kernel.Server }

func Register(k *kernel.Server, mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/guardrails/apply", surface{kernel: k}.apply)
}

func (s surface) apply(w http.ResponseWriter, r *http.Request) {
	x, ok := s.enter(w, r)
	if !ok {
		return
	}
	defer s.kernel.Gate.Release(r.Context())
	var in guardrails.Application
	if err := httpwire.DecodeUnique(r, &in, guardrails.MaxContentBytes); err != nil {
		s.refuse(w, x, fault.InvalidRequest("invalid_request", "Supply a policy revision, phase and bounded text segments.", nil))
		return
	}
	defer s.kernel.Settle.SettleAdmission(context.WithoutCancel(r.Context()), x)
	applied, e := s.applyPolicy(r.Context(), w.Header(), x, in)
	s.reply(w, applied, e)
	s.kernel.Settle.Finish(x, &kernel.Outcome{Err: e}, status(e))
}

func (s surface) reply(w http.ResponseWriter, applied guardrails.AppliedResult, e *fault.Error) {
	if e != nil {
		fault.WriteError(w, e)
		return
	}
	fault.WriteJSON(w, applied)
}

func status(e *fault.Error) int {
	if e != nil {
		return e.Status
	}
	return http.StatusOK
}

func (s surface) enter(w http.ResponseWriter, r *http.Request) (*kernel.Call, bool) {
	x := s.kernel.Inference.NewGuardrailCall(w, r)
	if !s.kernel.Gate.Admit(r.Context()) {
		s.refuse(w, x, fault.Overloaded)
		return x, false
	}
	authority, failure := s.kernel.Gate.Authenticate(r, "guardrails")
	if failure != nil {
		s.kernel.Gate.Release(r.Context())
		s.refuse(w, x, failure)
		return x, false
	}
	labels, failure := ingress.ParseAttribution(r, authority)
	if failure != nil {
		s.kernel.Gate.Release(r.Context())
		s.refuse(w, x, failure)
		return x, false
	}
	x.BindGuardrailCaller(authority, labels)
	return x, true
}

func (s surface) refuse(w http.ResponseWriter, x *kernel.Call, failure *fault.Error) {
	fault.WriteError(w, failure)
	s.kernel.Settle.RecordRequestRejection(x, failure)
}

func (s surface) applyPolicy(ctx context.Context, headers http.Header, x *kernel.Call, in guardrails.Application) (guardrails.AppliedResult, *fault.Error) {
	result, err := guardeval.Apply(ctx, s.kernel.Inference.StartGuardrailSession(x), in, func() (guardrails.PolicyRevision, *guardrails.Engine, error) {
		return x.Snapshot().CompileGuardrailPolicy(in.PolicyRevisionID)
	})
	if err != nil && !errors.Is(err, guardrails.ErrBlocked) {
		return guardrails.AppliedResult{}, fault.Guardrail(err)
	}
	x.WriteGuardrailHeaders(headers)
	return guardrails.Applied(result, err), nil
}
