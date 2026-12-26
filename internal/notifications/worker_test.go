package notifications

import (
	"slices"
	"testing"
	"time"
)

func TestPartitionDeliveries(t *testing.T) {
	t.Parallel()

	if got := partitionDeliveries(nil); len(got) != 0 {
		t.Fatalf("partitionDeliveries(nil) = %v, want empty", got)
	}

	input := []delivery{
		{id: "a1", incidentKey: "inc-a"},
		{id: "u1", incidentKey: ""},
		{id: "b1", incidentKey: "inc-b"},
		{id: "a2", incidentKey: "inc-a"},
		{id: "u2", incidentKey: ""},
		{id: "a3", incidentKey: "inc-a"},
		{id: "b2", incidentKey: "inc-b"},
	}

	groups := partitionDeliveries(input)
	want := [][]string{
		{"a1", "a2", "a3"},
		{"u1"},
		{"b1", "b2"},
		{"u2"},
	}
	if len(groups) != len(want) {
		t.Fatalf("got %d groups, want %d", len(groups), len(want))
	}
	for i, group := range groups {
		gotIDs := make([]string, len(group))
		for j, d := range group {
			gotIDs[j] = d.id
		}
		if !slices.Equal(gotIDs, want[i]) {
			t.Errorf("group[%d] = %v, want %v", i, gotIDs, want[i])
		}
	}
}

func TestDeliveryWorkerDefaults(t *testing.T) {
	t.Parallel()

	var zero deliveryWorker
	if got := zero.concurrency(); got != defaultDeliveryConcurrency {
		t.Errorf("default concurrency = %d, want %d", got, defaultDeliveryConcurrency)
	}
	if got := zero.leaseDuration(); got != deliveryLeaseDuration {
		t.Errorf("default leaseDuration = %v, want %v", got, deliveryLeaseDuration)
	}
	if deliveryLeaseDuration <= channelTimeout {
		t.Errorf("deliveryLeaseDuration (%v) must exceed channelTimeout (%v)", deliveryLeaseDuration, channelTimeout)
	}

	custom := deliveryWorker{DeliveryConfig: DeliveryConfig{
		Concurrency:   12,
		LeaseDuration: 45 * time.Second,
	}}
	if got := custom.concurrency(); got != 12 {
		t.Errorf("custom concurrency = %d, want 12", got)
	}
	if got := custom.leaseDuration(); got != 45*time.Second {
		t.Errorf("custom leaseDuration = %v, want 45s", got)
	}
}
