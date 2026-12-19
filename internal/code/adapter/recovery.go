package adapter

import (
	"net/http"
	"slices"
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
	if !ok || !single {
		return Rejection{}, false
	}
	errType, errCode, message := codexErrorFields(document, typeName, code)
	if isCodexAccountDeactivated(errType, errCode, message) {
		return Rejection{}, false
	}
	var envelope string
	switch {
	case typeName == "authentication_error" && code == "invalid_api_key":
		outcome := (upstream.Classifier{AtMostOnce: true}).Classify(upstream.Evidence{Reached: true, Status: status, Error: &wire.UpstreamError{Type: typeName, Code: code}})
		if outcome.Acceptance != upstream.Terminal || outcome.Class != upstream.Credential {
			return Rejection{}, false
		}
		envelope = "codex_invalid_api_key"
	case slices.Contains([]string{"token_expired", "invalid_token", "expired_token", "unauthorized"}, errCode) ||
		slices.Contains([]string{"token_expired", "invalid_token", "expired_token"}, errType):
		envelope = "codex_token_expired"
	default:
		return Rejection{}, false
	}
	return Rejection{Class: upstream.Credential, Envelope: envelope, RetryAt: rejectionRetryAt(document, headers, now)}, true
}
