package code

import (
	"context"
	"net/http"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
)

func (f *Forwarder) codeRefuse(w http.ResponseWriter, r *http.Request, route codemode.Route, keyID, digest string, err error) {
	refusal := requestpolicy.Refusal(err)
	f.recordCodeRefusal(r.Context(), route, keyID, digest, refusal.Code)
	requestpolicy.WriteError(w, r, refusal)
}

func (f *Forwarder) recordCodeRefusal(ctx context.Context, route codemode.Route, keyID, digest, code string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = f.observer.RecordRefusal(ctx, route, keyID, digest, code)
}
