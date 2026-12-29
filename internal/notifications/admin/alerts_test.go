package admin

import (
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
)

func TestParseRuleAllowsOptionalDestination(t *testing.T) {
	t.Parallel()
	target, err := parseRule(ruleInput{
		Name:          "In-app provider error rate",
		Event:         contract.NotificationEventProviderErrorRate,
		DestinationID: nil,
	}, nil)
	if err != nil {
		t.Fatalf("parseRule with nil destination failed: %v", err)
	}
	if target.destinationID != nil {
		t.Fatalf("destinationID = %v, want nil", *target.destinationID)
	}

	empty := "   "
	target, err = parseRule(ruleInput{
		Name:          "In-app latency",
		Event:         contract.NotificationEventRouteLatency,
		DestinationID: &empty,
	}, nil)
	if err != nil {
		t.Fatalf("parseRule with blank destination failed: %v", err)
	}
	if target.destinationID != nil {
		t.Fatalf("destinationID = %v, want nil", *target.destinationID)
	}

	bad := "not-a-uuid"
	if _, err := parseRule(ruleInput{
		Name:          "Invalid destination",
		Event:         contract.NotificationEventRouteLatency,
		DestinationID: &bad,
	}, nil); err == nil {
		t.Fatal("parseRule with invalid destination accepted, want rejection")
	}
}

func TestParseAlertFilters(t *testing.T) {
	t.Parallel()
	if got, err := parseAlertStatusFilter(""); err != nil || got != nil {
		t.Fatalf("empty status filter = (%v, %v), want (nil, nil)", got, err)
	}
	for _, valid := range []string{"open", "resolved", "dismissed"} {
		got, err := parseAlertStatusFilter(valid)
		if err != nil || got == nil || *got != valid {
			t.Fatalf("status filter %q = (%v, %v)", valid, got, err)
		}
	}
	if _, err := parseAlertStatusFilter("archived"); err == nil {
		t.Fatal("invalid status accepted, want rejection")
	}

	if got, err := parseAlertEventFilter(""); err != nil || got != nil {
		t.Fatalf("empty event filter = (%v, %v), want (nil, nil)", got, err)
	}
	if got, err := parseAlertEventFilter("spend.spike"); err != nil || got == nil || *got != "spend.spike" {
		t.Fatalf("valid event filter = (%v, %v)", got, err)
	}
	if _, err := parseAlertEventFilter("unknown.event"); err == nil {
		t.Fatal("invalid event accepted, want rejection")
	}

	if got, err := parseAlertProjectFilter(""); err != nil || got != nil {
		t.Fatalf("empty project filter = (%v, %v), want (nil, nil)", got, err)
	}
	projID := "3a5f21c8-7d44-4e91-8b2c-9d0e6f31a507"
	if got, err := parseAlertProjectFilter(projID); err != nil || got == nil || *got != projID {
		t.Fatalf("valid project filter = (%v, %v)", got, err)
	}
	if _, err := parseAlertProjectFilter("not-a-uuid"); err == nil {
		t.Fatal("invalid project_id accepted, want rejection")
	}
}
