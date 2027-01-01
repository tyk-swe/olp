package notifications

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestKeyRotatedEventDefinition(t *testing.T) {
	t.Parallel()
	def, ok := events[EventKeyRotated]
	if !ok {
		t.Fatalf("EventKeyRotated (%q) not registered in events", EventKeyRotated)
	}
	if !def.ProjectScoped {
		t.Fatal("EventKeyRotated should be ProjectScoped")
	}
	if _, err := def.normalize(nil); err != nil {
		t.Fatalf("normalize(nil) failed: %v", err)
	}
	if _, err := def.normalize(json.RawMessage(`{"unknown":1}`)); err == nil {
		t.Fatal("normalize accepted unknown field for key.rotated")
	}
}

func TestKeyRotatedPayloadContainsMetadataOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	until := now.Add(24 * time.Hour)
	projectID := "3a5f21c8-7d44-4e91-8b2c-9d0e6f31a507"

	rotatedPayload, err := json.Marshal(KeyRotated{
		APIKeyID:         "7f0b6d0e-4b2a-4c55-9d43-0c3c8d6c1a10",
		APIKeyName:       "billing-prod",
		ProjectID:        &projectID,
		LookupID:         "abc123",
		RotatedAt:        now,
		OverlapExpiresAt: &until,
		ClaimExpiresAt:   &until,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(rotatedPayload)), `"secret"`) {
		t.Fatalf("KeyRotated payload must never contain a secret field: %s", rotatedPayload)
	}
}
