package kernel

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/usage"
)

func gateError(gate gateResult) *fault.Error {
	switch gate.verdict {
	case gateRejected:
		return gate.rejection.Fault()
	case gateExpired:
		return (&AttemptFailure{class: ClassTimeout}).Fault()
	}
	return fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "The pinned credential cannot currently serve this object.")
}

func (s *Settlement) WriteStateJSON(w http.ResponseWriter, x *Run, body []byte, exchanges ...*PinnedExchange) {
	s.WriteStateJSONStatus(w, x, body, http.StatusOK, exchanges...)
}

func (s *Settlement) WriteStateJSONStatus(w http.ResponseWriter, x *Run, body []byte, status int, exchanges ...*PinnedExchange) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	if body != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	x.ResponseHeaders(w.Header(), false)
	w.WriteHeader(status)
	n, err := w.Write(body)
	if err == nil && n == len(body) {
		err = http.NewResponseController(w).Flush()
	}
	if err != nil || n != len(body) {
		x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "client_delivery_failed", "The resource result could not be delivered.")
		for _, exchange := range exchanges {
			exchange.Delivery(DeliveryState(n))
		}
		s.Finish(x, &Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: true}, 0)
		return
	}
	if n > 0 {
		x.Delivered(s.Now())
	}
	for _, exchange := range exchanges {
		exchange.Delivery(usage.ClientTerminal)
	}
	s.Finish(x, &Outcome{Committed: true}, status)
}

func ListArgs(r *http.Request) (int, string, *fault.Error) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxResourceList {
			param := "limit"
			return 0, "", fault.InvalidRequest("invalid_value", "limit must be an integer between 1 and 100.", &param)
		}
		limit = parsed
	}
	after := r.URL.Query().Get("after")
	if after != "" && !strings.Contains(after, "_") {
		param := "after"
		return 0, "", fault.InvalidRequest("invalid_value", "after must be a gateway object identifier.", &param)
	}
	return limit, after, nil
}

func (e *PinnedExchange) CompleteRetainedControl() {
	if e.request.Bindings.retainedAdmission != nil {
		e.ObserveTokenlessUsage()
	}
	e.Complete(ClassSuccess)
}
