package kernel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/usage"
)

func (s *Settlement) DeliverResourceContent(ctx context.Context, w http.ResponseWriter, x *Run, exchange *PinnedExchange, reader io.Reader, expected int64, failureMessage string) {
	x.ResponseHeaders(w.Header(), false)
	w.WriteHeader(http.StatusOK)
	written, err := io.Copy(w, reader)
	if err != nil || written != expected || http.NewResponseController(w).Flush() != nil {
		exchange.Delivery(DeliveryState(written))
		x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "client_delivery_failed", failureMessage)
		s.finishContext(ctx, x, &Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: true}, x.Accounting.Failure.Status)
		return
	}
	if written > 0 {
		x.Delivered(s.Now())
	}
	exchange.Delivery(usage.ClientTerminal)
	s.finishContext(ctx, x, &Outcome{Committed: true}, http.StatusOK)
}

func MustJSON(value any) []byte {
	out, _ := json.Marshal(value)
	return out
}
