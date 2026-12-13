package notifications

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/management"
)

func TestEveryPublishedEventHasOneSpec(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas struct {
				NotificationEvent struct {
					Enum []Event `json:"enum"`
				} `json:"NotificationEvent"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &spec); err != nil {
		t.Fatal(err)
	}
	published := spec.Components.Schemas.NotificationEvent.Enum
	handled := slices.Sorted(maps.Keys(events))
	slices.Sort(published)
	if len(published) == 0 || !slices.Equal(published, handled) {
		t.Fatalf("published events %v, handled events %v", published, handled)
	}
}
