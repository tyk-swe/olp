package problem

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestValidateTextCountsCharactersIncludingPadding(t *testing.T) {
	t.Parallel()
	if err := ValidateText("name", "雪é", 2); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"", " \t", "\u2003", "雪é ", "abc"} {
		var p *Problem
		if err := ValidateText("name", s, 2); !errors.As(err, &p) || p.Status != 422 || p.Field != "name" || p.Error() != "validation_failed" || !strings.Contains(p.Detail, "2") {
			t.Errorf("%q got %#v", s, err)
		}
	}
}

func TestContractRefusalPreservesReasonAndAddsApplicableAdvice(t *testing.T) {
	t.Parallel()
	for requirement, hint := range map[string]string{
		"explicit_profile":         "without a profile",
		"strict_profile":           "use this profile",
		"operation_contract":       "translate",
		"native_media_contract":    "translate",
		"native_batch_contract":    "translate",
		"native_realtime_contract": "translate",
		"unknown":                  "",
	} {
		cause := &oif.Incompatibility{Code: "incompatible", Message: "Missing capability.", Requirement: requirement}
		p := FromContract(fmt.Errorf("route: %w", cause))
		if p == nil || p.Status != 422 || p.Code != cause.Code || !strings.HasPrefix(p.Detail, cause.Message) || !strings.Contains(p.Detail, hint) || (hint == "" && p.Detail != cause.Message) {
			t.Errorf("%s got %#v", requirement, p)
		}
	}
	if FromContract(Forbidden()) != nil || FromContract(nil) != nil {
		t.Fatal("unrelated failure treated as contract refusal")
	}
}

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
