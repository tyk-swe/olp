package kernel

import (
	"io"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/upstream"
)

func rejectHTTPResponse(x *Run, state *attemptState, config connectors.Config, resp *http.Response, now time.Time) (string, *AttemptFailure) {
	var raw []byte
	if resp.Body != nil {
		raw, _ = io.ReadAll(io.LimitReader(resp.Body, ErrorBodyLimit))
		_ = resp.Body.Close()
	}
	status, stated := config.Rejection(resp.StatusCode, resp.Header, raw)
	x.mu.Lock()
	redacted := x.Accounting.redacted(stated)
	x.mu.Unlock()
	failure := &AttemptFailure{Status: status, upstream: redacted}
	class := state.rejected(status, failure.upstream)
	if class == classRateLimit || (class == ClassUpstreamServer && status == http.StatusServiceUnavailable) {
		failure.retryAfter = upstream.RetryAfter(resp.Header.Get("Retry-After"), now)
	}
	return class, failure
}
