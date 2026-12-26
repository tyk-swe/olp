package capture

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestSettingsValidateLocalRetention(t *testing.T) {
	t.Parallel()

	ttl := 3600
	valid := validSettings()
	valid.LocalRetentionEnabled = true
	valid.LocalRetentionTTLSeconds = &ttl
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid local retention policy rejected: %v", err)
	}

	tooShort := 30
	tooLong := MaxLocalRetentionTTLSeconds + 1
	cases := map[string]func(*Settings){
		"enabled without ttl":       func(s *Settings) { s.LocalRetentionEnabled = true; s.LocalRetentionTTLSeconds = nil },
		"enabled ttl too short":     func(s *Settings) { s.LocalRetentionEnabled = true; s.LocalRetentionTTLSeconds = &tooShort },
		"enabled ttl too long":      func(s *Settings) { s.LocalRetentionEnabled = true; s.LocalRetentionTTLSeconds = &tooLong },
		"enabled without redactors": func(s *Settings) { s.LocalRetentionEnabled = true; s.LocalRetentionTTLSeconds = &ttl; s.Redact = nil },
		"disabled with ttl":         func(s *Settings) { s.LocalRetentionEnabled = false; s.LocalRetentionTTLSeconds = &ttl },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := validSettings()
			mutate(&s)
			if err := s.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}
}

func TestCollectorLocalPayloadRequiresRedactor(t *testing.T) {
	t.Parallel()

	m := NewManager(nil, nil, "", nil, nil)
	c := &Collector{
		manager:        m,
		policyID:       "policy-1",
		etag:           "etag-1",
		requestID:      "req-1",
		maxBytes:       4096,
		include:        []Include{Input, Output},
		localRetention: true,
		redactor:       nil, // unredacted!
	}
	c.CaptureDocument(map[string]json.RawMessage{
		"messages": json.RawMessage(`[{"role":"user","content":"secret@example.com"}]`),
	})
	c.captureOutput("response text")

	record, local, err := c.recordWithLocal(context.Background(), Identity{
		Route:     "support-chat",
		ProjectID: "proj-1",
		Outcome:   "success",
		Mode:      Unary,
	}, time.Now())
	if err != nil {
		t.Fatalf("recordWithLocal: %v", err)
	}
	if len(record) == 0 {
		t.Fatal("expected external capture record")
	}
	if local != nil {
		t.Fatalf("expected nil local payload when redactor is absent, got %+v", local)
	}
}
