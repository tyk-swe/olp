package adapter

import (
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/upstream"
)

type Rejection struct {
	Class    upstream.Class
	Envelope string
	RetryAt  time.Time
}

func (v Vendor) InitialRejection(endpoint Endpoint, status int, body []byte, headers http.Header, now time.Time) (Rejection, bool) {
	if v.initialRejection != nil {
		if rejection, ok := v.initialRejection(endpoint, status, body, headers, now); ok {
			return rejection, true
		}
	}
	if status == 429 {
		classification, ok := v.Classify(endpoint, status, body, headers, now)
		if !ok || !classification.NotExecuted {
			return Rejection{}, false
		}
		return Rejection{Class: upstream.RateLimit, Envelope: classification.Envelope, RetryAt: classification.RetryAt}, true
	}
	return Rejection{}, false
}

func codexInitialRejection(endpoint Endpoint, status int, body []byte, headers http.Header, now time.Time) (Rejection, bool) {
	if endpoint.Observation != ObserveCodex || status != 401 {
		return Rejection{}, false
	}
	document, typeName, code, single, ok := rejectionDocument(body)
	if !ok || !single || typeName != "authentication_error" || code != "invalid_api_key" {
		return Rejection{}, false
	}
	outcome := (upstream.Classifier{AtMostOnce: true}).Classify(upstream.Evidence{Reached: true, Status: status, Error: &wire.UpstreamError{Type: typeName, Code: code}})
	if outcome.Acceptance != upstream.Terminal || outcome.Class != upstream.Credential {
		return Rejection{}, false
	}
	return Rejection{Class: outcome.Class, Envelope: "codex_invalid_api_key", RetryAt: rejectionRetryAt(document, headers, now)}, true
}
