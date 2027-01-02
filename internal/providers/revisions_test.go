package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestScanRevisionProjectionsMatchScanRevision(t *testing.T) {
	t.Parallel()

	activatedAt := time.Date(2026, 6, 15, 14, 45, 0, 0, time.FixedZone("UTC+3", 3*3600))
	credVersion := 4

	cases := []struct {
		name        string
		configJSON  string
		kind        string
		modelsJSON  string
		slotsJSON   string
		credVersion any
	}{
		{
			name:        "populated models and certified capabilities",
			configJSON:  `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"vendor_id":"openai"}}`,
			kind:        "openai",
			modelsJSON:  `[{"id":"m-2","upstream_model":"gpt-4o","display_name":"GPT-4o","capabilities":[{"operation":"chat","surface":"openai","mode":"sync","source":"certified","tool_calls":true},{"operation":"embeddings","surface":"openai","mode":"sync","source":"declared"}]},{"id":"m-1","upstream_model":"gpt-4o-mini","display_name":"GPT-4o Mini","capabilities":[{"operation":"chat","surface":"openai","mode":"sync","source":"certified"}]}]`,
			slotsJSON:   `[{"id":"slot-1","name":"default","default":true,"credential_version":4}]`,
			credVersion: credVersion,
		},
		{
			name:        "empty models array and nil credential version",
			configJSON:  `{"kind":"vertex_ai","auth_mode":"adc","profile_id":"vertex-gemini","profile_revision":"1","cloud_region":"us-central1","cloud_project":"proj-1","options":{}}`,
			kind:        "vertex_ai",
			modelsJSON:  `[]`,
			slotsJSON:   `[]`,
			credVersion: nil,
		},
		{
			name:        "models without capabilities field",
			configJSON:  `{"kind":"openai_compatible","auth_mode":"none","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:8080/v1","options":{}}`,
			kind:        "openai_compatible",
			modelsJSON:  `[{"id":"m-1","upstream_model":"local-llm","display_name":"Local LLM"}]`,
			slotsJSON:   `[]`,
			credVersion: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fullRow := stubRow{values: []any{
				"rev-id-1", "prov-id-1", 3, "Revision 3",
				[]byte(tc.configJSON), []byte(tc.modelsJSON), []byte(tc.slotsJSON),
				tc.credVersion, "etag-1", "user-1", activatedAt,
			}}
			full, err := scanRevision(fullRow)
			if err != nil {
				t.Fatalf("scanRevision() error = %v", err)
			}
			modelCount, capCount, certCount := revisionCounts(full)

			listRow := stubRow{values: []any{
				"rev-id-1", "prov-id-1", 3, "Revision 3", tc.kind,
				tc.credVersion, "user-1", activatedAt,
				modelCount, capCount, certCount,
			}}
			gotListItem, err := scanRevisionListItem(listRow)
			if err != nil {
				t.Fatalf("scanRevisionListItem() error = %v", err)
			}
			wantListItem := revisionListItem{revisionSummary: expectedRevisionSummary(full), Kind: full.Configuration.Kind}
			gotListJSON, err := json.Marshal(gotListItem)
			if err != nil {
				t.Fatal(err)
			}
			wantListJSON, err := json.Marshal(wantListItem)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(gotListJSON, wantListJSON) {
				t.Fatalf("revisionListItem JSON mismatch:\ngot:  %s\nwant: %s", gotListJSON, wantListJSON)
			}

			detailRow := stubRow{values: []any{
				"rev-id-1", "prov-id-1", 3, "Revision 3", []byte(tc.configJSON),
				tc.credVersion, "etag-1", "user-1", activatedAt,
				modelCount, capCount, certCount,
			}}
			gotDetail, err := scanRevisionDetail(detailRow)
			if err != nil {
				t.Fatalf("scanRevisionDetail() error = %v", err)
			}
			wantDetail := revisionDetail{revisionSummary: expectedRevisionSummary(full), Configuration: full.Configuration, SourceETag: full.SourceETag}
			gotDetailJSON, err := json.Marshal(gotDetail)
			if err != nil {
				t.Fatal(err)
			}
			wantDetailJSON, err := json.Marshal(wantDetail)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(gotDetailJSON, wantDetailJSON) {
				t.Fatalf("revisionDetail JSON mismatch:\ngot:  %s\nwant: %s", gotDetailJSON, wantDetailJSON)
			}
		})
	}
}

func TestLoadRevisionHelpersNotFoundAndEmptyModels(t *testing.T) {
	t.Parallel()

	q := &readOnlyQueryer{}
	page := database.Pagination{Limit: 10, Before: "ffffffff-ffff-ffff-ffff-ffffffffffff"}

	t.Run("invalid ref returns 404 problem", func(t *testing.T) {
		t.Parallel()
		for _, call := range []func() error{
			func() error { _, err := loadRevisionDetail(t.Context(), q, "prov-1", "not-a-uuid"); return err },
			func() error {
				_, err := loadRevisionModelsPage(t.Context(), q, "prov-1", "not-a-uuid", page)
				return err
			},
		} {
			err := call()
			prob, ok := errors.AsType[*problem.Problem](err)
			if !ok || prob.Status != 404 {
				t.Fatalf("err = %#v, want 404 problem", err)
			}
		}
	})

	t.Run("missing revision returns pgx.ErrNoRows", func(t *testing.T) {
		t.Parallel()
		for _, ref := range []string{"42", "11111111-1111-1111-1111-111111111111"} {
			if _, err := loadRevisionDetail(t.Context(), q, "prov-1", ref); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("loadRevisionDetail(%q) err = %v, want pgx.ErrNoRows", ref, err)
			}
			if _, err := loadRevisionModelsPage(t.Context(), q, "prov-1", ref, page); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("loadRevisionModelsPage(%q) err = %v, want pgx.ErrNoRows", ref, err)
			}
		}
	})

	t.Run("decodeRevisionModelsPage handles empty and populated arrays", func(t *testing.T) {
		t.Parallel()
		empty, err := decodeRevisionModelsPage([]byte(`[]`))
		if err != nil {
			t.Fatalf("decodeRevisionModelsPage([]) error = %v", err)
		}
		if empty == nil || len(empty) != 0 {
			t.Fatalf("decodeRevisionModelsPage([]) = %#v, want empty non-nil slice", empty)
		}

		certAt := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
		input := []routing.RevisionModel{
			{
				ID:            "00000000-0000-0000-0000-000000000002",
				UpstreamModel: "gpt-4o",
				DisplayName:   "GPT-4o",
				Capabilities: []routing.RevisionCapability{
					{Operation: "chat", Surface: "openai", Mode: "sync", Source: "certified", ToolCalls: true, CertifiedAt: &certAt},
				},
			},
			{
				ID:            "00000000-0000-0000-0000-000000000001",
				UpstreamModel: "gpt-4o-mini",
				DisplayName:   "GPT-4o Mini",
			},
		}
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodeRevisionModelsPage(raw)
		if err != nil {
			t.Fatalf("decodeRevisionModelsPage() error = %v", err)
		}
		want := []modelReply{publishedModelReply(input[0]), publishedModelReply(input[1])}
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Fatalf("decodeRevisionModelsPage JSON mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
		}
	})
}

func revisionCounts(v *revisionRow) (models, capabilities, certified int64) {
	for _, m := range v.Models {
		models++
		for _, c := range m.Capabilities {
			capabilities++
			if c.Source == "certified" {
				certified++
			}
		}
	}
	return models, capabilities, certified
}

func expectedRevisionSummary(v *revisionRow) revisionSummary {
	models, capabilities, certified := revisionCounts(v)
	return revisionSummary{ID: v.ID, ProviderID: v.ProviderID, Revision: v.Revision, Name: v.Name, ConnectorReady: true, ActivatedBy: v.ActivatedBy, ActivatedAt: v.ActivatedAt, ModelCount: models, EnabledModelCount: models, CapabilityCount: capabilities, CertifiedCapabilityCount: certified, HistoricalCredentialVersion: v.CredentialVersion}
}

func buildLargeRevisionModelsJSON(modelCount int) []byte {
	var b strings.Builder
	b.WriteByte('[')
	for i := range modelCount {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":"00000000-0000-0000-0000-%012d","upstream_model":"model-%04d","display_name":"Model %04d","capabilities":[{"operation":"chat","surface":"openai","mode":"sync","source":"certified","tool_calls":true},{"operation":"embeddings","surface":"openai","mode":"sync","source":"declared"}]}`, i+1, i, i)
	}
	b.WriteByte(']')
	return []byte(b.String())
}

func BenchmarkScanRevisionProjectionsVsScanRevision(b *testing.B) {
	now := time.Now().UTC()
	largeConfig := buildLargeConfigJSON(200)
	largeModels := buildLargeRevisionModelsJSON(200)
	slots := []byte(`[{"id":"slot-1","name":"default","default":true,"credential_version":1}]`)

	fullRow := stubRow{values: []any{
		"rev-1", "prov-1", 1, "Revision 1",
		largeConfig, largeModels, slots,
		1, "etag-1", "user-1", now,
	}}
	listRow := stubRow{values: []any{
		"rev-1", "prov-1", 1, "Revision 1", "openai",
		1, "user-1", now,
		int64(200), int64(400), int64(200),
	}}
	detailRow := stubRow{values: []any{
		"rev-1", "prov-1", 1, "Revision 1", largeConfig,
		1, "etag-1", "user-1", now,
		int64(200), int64(400), int64(200),
	}}

	b.Run("scanRevision", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			v, err := scanRevision(fullRow)
			if err != nil {
				b.Fatal(err)
			}
			_ = revisionListItem{revisionSummary: expectedRevisionSummary(v), Kind: v.Configuration.Kind}
		}
	})

	b.Run("scanRevisionListItem", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := scanRevisionListItem(listRow); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("scanRevisionDetail", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := scanRevisionDetail(detailRow); err != nil {
				b.Fatal(err)
			}
		}
	})
}
