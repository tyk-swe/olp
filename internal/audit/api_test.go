package audit

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/exportfmt"
)

func TestParseAuditFilters(t *testing.T) {
	t.Parallel()

	validTokenID := uuid.NewString()
	validUserID := uuid.NewString()

	t.Run("accepts valid expanded filters", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/audit?actor_type=management_token&actor_management_token_id="+validTokenID+"&actor_user_id="+validUserID+"&source_ip=198.51.100.7&outcome=success", nil)
		f, err := parseAuditFilters(r)
		if err != nil {
			t.Fatalf("parseAuditFilters error: %v", err)
		}
		if f.actorType != "management_token" || f.sourceIP != "198.51.100.7" || f.outcome != "success" {
			t.Fatalf("unexpected parsed filters: %+v", f)
		}
		if f.actorManagementTokenID != validTokenID || f.actorUserID != validUserID {
			t.Fatalf("unexpected actor IDs: %+v", f)
		}
	})

	t.Run("accepts IPv6 source_ip", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/audit?source_ip=2001:db8::1", nil)
		f, err := parseAuditFilters(r)
		if err != nil {
			t.Fatalf("parseAuditFilters IPv6 error: %v", err)
		}
		if f.sourceIP != "2001:db8::1" {
			t.Fatalf("got sourceIP %q, want 2001:db8::1", f.sourceIP)
		}
	})

	cases := []struct {
		name  string
		query string
	}{
		{"unknown actor_type", "actor_type=robot"},
		{"invalid actor_management_token_id", "actor_management_token_id=not-a-uuid"},
		{"invalid actor_user_id", "actor_user_id=not-a-uuid"},
		{"invalid source_ip", "source_ip=not-an-ip"},
		{"unknown outcome", "outcome=maybe"},
		{"inverted time range", "occurred_after=2026-01-02T00:00:00Z&occurred_before=2026-01-01T00:00:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/audit?"+tc.query, nil)
			if _, err := parseAuditFilters(r); err == nil {
				t.Fatalf("expected error for %s", tc.query)
			}
		})
	}
}

func TestEncodeAuditCSVSanitizesFormulas(t *testing.T) {
	t.Parallel()

	items := []auditListItem{
		{
			ID:           "evt-1",
			OccurredAt:   "2026-12-24T00:00:00Z",
			ActorType:    "user",
			ActorLabel:   ptr.NonZero("=CMD|' /C calc'!A0"),
			Action:       "+provider.update",
			ResourceType: "-provider",
			ResourceID:   ptr.NonZero("@evil"),
			Outcome:      "success",
			SourceIP:     ptr.NonZero("198.51.100.1"),
			BeforeValue:  json.RawMessage(`{"max_budget":100}`),
			AfterValue:   json.RawMessage(`{"max_budget":200}`),
		},
	}

	raw, err := encodeAuditCSV(slices.All(items))
	if err != nil {
		t.Fatalf("encodeAuditCSV error: %v", err)
	}
	records, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected header + 1 row, got %d", len(records))
	}
	row := records[1]
	if row[6] != "'=CMD|' /C calc'!A0" || row[7] != "'+provider.update" || row[8] != "'-provider" || row[9] != "'@evil" {
		t.Fatalf("formula injection cells were not sanitized: %#v", row)
	}
	if row[13] != `{"max_budget":100}` || row[14] != `{"max_budget":200}` {
		t.Fatalf("unexpected diff columns: before=%q after=%q", row[13], row[14])
	}
}

func TestEncodeAuditJSONLAndRowCap(t *testing.T) {
	t.Parallel()

	items := []auditListItem{
		{
			ID:           "evt-1",
			OccurredAt:   "2026-12-24T00:00:00Z",
			ActorType:    "management_token",
			Action:       "budget_group.update",
			ResourceType: "budget_group",
			Outcome:      "success",
			BeforeValue:  json.RawMessage(`{"limit":10}`),
			AfterValue:   json.RawMessage(`{"limit":20}`),
		},
	}
	raw, err := encodeAuditJSONL(slices.All(items))
	if err != nil {
		t.Fatalf("encodeAuditJSONL error: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 JSONL line, got %d", len(lines))
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil {
		t.Fatalf("unmarshal JSONL line: %v", err)
	}
	if decoded["id"] != "evt-1" || decoded["before_value"] == nil || decoded["after_value"] == nil {
		t.Fatalf("unexpected JSONL record: %+v", decoded)
	}

	tooMany := make([]auditListItem, exportMaxRows+1)
	for _, fn := range []auditEncoder{encodeAuditCSV, encodeAuditJSONL} {
		_, err := fn(slices.All(tooMany))
		var p *problem.Problem
		if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity || p.Code != "export_too_large" {
			t.Fatalf("expected 422 export_too_large, got %v", err)
		}
	}
}

func TestAuditExportStopsReadingAtByteLimit(t *testing.T) {
	item := auditListItem{AfterValue: json.RawMessage(`"` + strings.Repeat("x", 64<<10-2) + `"`)}
	for _, encode := range []auditEncoder{encodeAuditCSV, encodeAuditJSONL} {
		const maxRead = exportfmt.MaxBytes/(64<<10) + 1
		_, err := encode(func(yield func(int, auditListItem) bool) {
			for i := range maxRead {
				if !yield(i, item) {
					return
				}
			}
			t.Fatal("encoder continued reading past the byte limit")
		})
		var p *problem.Problem
		if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity || p.Code != "export_too_large" {
			t.Fatalf("expected 422 export_too_large, got %v", err)
		}
	}
}
