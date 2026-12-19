package problem

import (
	"testing"
)

func TestKindDistinguishesCallerAndUpstreamFailures(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]ErrorKind{
		Forbidden().Error():           Auth,
		NotFound.Error():              Client,
		"upstream_permission_denied":  Upstream,
		"upstream_rate_limit":         Upstream,
		"rate_limit_exceeded":         Limit,
		"cost_limit_exceeded":         Budget,
		"guardrail_unavailable":       Guardrail,
		"client_delivery_failed":      Cancelled,
		"request_timeout":             Timeout,
		"fidelity_protocol_violation": Upstream,
		"unsupported_parameter":       Client,
		"unclassified":                Internal,
	} {
		if got := Kind(code); got != want {
			t.Errorf("%s classified as %s, want %s", code, got, want)
		}
	}
}
