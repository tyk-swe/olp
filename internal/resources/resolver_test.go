package resources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeRows struct {
	pgx.Rows
	rows [][]any
	idx  int
}

func (f *fakeRows) Close()                                       {}
func (f *fakeRows) Err() error                                   { return nil }
func (f *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (f *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (f *fakeRows) Next() bool {
	if f.idx >= len(f.rows) {
		return false
	}
	f.idx++
	return true
}
func (f *fakeRows) Scan(dest ...any) error {
	row := f.rows[f.idx-1]
	if len(dest) != len(row) {
		return fmt.Errorf("scan column mismatch: got %d want %d", len(dest), len(row))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = row[i].(string)
		case *[]byte:
			if row[i] == nil {
				*d = nil
			} else {
				*d = row[i].([]byte)
			}
		case *[]string:
			*d = row[i].([]string)
		case *int:
			*d = row[i].(int)
		case *int64:
			switch v := row[i].(type) {
			case int:
				*d = int64(v)
			case int64:
				*d = v
			}
		case *bool:
			*d = row[i].(bool)
		case **string:
			if row[i] == nil {
				*d = nil
			} else {
				v := row[i].(string)
				*d = &v
			}
		case *time.Time:
			*d = row[i].(time.Time)
		case **time.Time:
			if row[i] == nil {
				*d = nil
			} else {
				v := row[i].(time.Time)
				*d = &v
			}
		default:
			return fmt.Errorf("unsupported scan dest %T", dest[i])
		}
	}
	return nil
}
func (f *fakeRows) Values() ([]any, error) { return nil, nil }
func (f *fakeRows) RawValues() [][]byte    { return nil }
func (f *fakeRows) Conn() *pgx.Conn        { return nil }

type fakeRow struct {
	row []any
	err error
}

func (f fakeRow) Scan(dest ...any) error {
	if f.err != nil {
		return f.err
	}
	rows := &fakeRows{rows: [][]any{f.row}, idx: 1}
	return rows.Scan(dest...)
}

type countingPinQueryer struct {
	providerRevs map[string][]any
	routeRevs    map[string][]any
	creds        map[string]bool // id -> revoked
	queries      int
}

func (q *countingPinQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	q.queries++
	id := args[0].(string)
	switch {
	case strings.Contains(sql, "olp.provider_revisions"):
		row, ok := q.providerRevs[id]
		if !ok {
			return fakeRow{err: pgx.ErrNoRows}
		}
		// Single-row query omits leading r.id::text column.
		return fakeRow{row: row[1:]}
	case strings.Contains(sql, "olp.route_revisions"):
		row, ok := q.routeRevs[id]
		if !ok {
			return fakeRow{err: pgx.ErrNoRows}
		}
		// Single-row query omits leading v.id::text column.
		return fakeRow{row: row[1:]}
	case strings.Contains(sql, "olp.provider_credentials"):
		revoked, ok := q.creds[id]
		if !ok {
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{row: []any{revoked}}
	default:
		return fakeRow{err: fmt.Errorf("unexpected query: %s", sql)}
	}
}

func (q *countingPinQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.queries++
	ids := args[0].([]string)
	var rows [][]any
	switch {
	case strings.Contains(sql, "olp.provider_revisions"):
		for _, id := range ids {
			if row, ok := q.providerRevs[id]; ok {
				rows = append(rows, row)
			}
		}
	case strings.Contains(sql, "olp.route_revisions"):
		for _, id := range ids {
			if row, ok := q.routeRevs[id]; ok {
				rows = append(rows, row)
			}
		}
	case strings.Contains(sql, "olp.provider_credentials"):
		for _, id := range ids {
			if revoked, ok := q.creds[id]; ok {
				rows = append(rows, []any{id, revoked})
			}
		}
	default:
		return nil, fmt.Errorf("unexpected query: %s", sql)
	}
	return &fakeRows{rows: rows}, nil
}

func fixturePinData() (*countingPinQueryer, *Resource) {
	providerID := uuid.NewString()
	providerRevID := uuid.NewString()
	routeID := uuid.NewString()
	routeRevID := uuid.NewString()
	targetID := uuid.NewString()
	slotID := uuid.NewString()
	credID := uuid.NewString()
	now := time.Now().UTC()

	providerConfig := []byte(`{"kind":"openai","base_url":"https://api.openai.com/v1","credential_source":"managed","profile_id":"openai","profile_revision":"1"}`)
	providerModels := []byte(`[{"upstream_model":"gpt-4o","enabled":true}]`)
	providerSlots := []byte(fmt.Sprintf(`[{"id":%q,"credential_id":%q,"enabled":true}]`, slotID, credID))
	routeTargets := []byte(fmt.Sprintf(`[{"id":%q,"provider_id":%q,"provider_model":"gpt-4o","timeout_ms":5000}]`, targetID, providerID))

	q := &countingPinQueryer{
		providerRevs: map[string][]any{
			providerRevID: {providerRevID, providerID, providerConfig, providerModels, providerSlots, "openai-main", "active", nil, nil},
		},
		routeRevs: map[string][]any{
			routeRevID: {routeRevID, routeID, "stores", 1, []byte(`["vector_store"]`), int64(10000), 1, routeTargets, now, []byte(`{}`), nil, []byte(`{"mode":"transformed"}`), []byte(`{}`)},
		},
		creds: map[string]bool{
			credID: false,
		},
	}
	res := &Resource{
		ID:                 LocalID("vector_store", uuid.New()),
		Kind:               "vector_store",
		RouteSlug:          "stores",
		ProviderID:         providerID,
		ProviderRevisionID: providerRevID,
		RouteRevisionID:    routeRevID,
		TargetID:           targetID,
		SlotID:             slotID,
		CredentialID:       &credID,
	}
	return q, res
}

func resolvePinBatch(ctx context.Context, q *countingPinQueryer, items []*Resource, operation string) ([]ResolveResult, error) {
	requests := make([]ResolveRequest, len(items))
	for i, item := range items {
		requests[i] = ResolveRequest{Resource: item, Operation: operation}
	}
	return resolvePinsBatch(ctx, q, requests)
}

func TestResolvePinBatchQueryCountAndParity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	for _, count := range []int{20, 100, 1000} {
		t.Run(fmt.Sprintf("items=%d", count), func(t *testing.T) {
			t.Parallel()
			q, base := fixturePinData()
			items := make([]*Resource, count)
			for i := range items {
				cp := *base
				cp.ID = LocalID("vector_store", uuid.New())
				items[i] = &cp
			}

			got, err := resolvePinBatch(ctx, q, items, "vector_store")
			if err != nil {
				t.Fatalf("resolvePinBatch: %v", err)
			}
			if q.queries != 3 {
				t.Fatalf("resolvePinBatch issued %d SQL queries for %d items, want 3", q.queries, count)
			}
			if len(got) != count {
				t.Fatalf("got %d results, want %d", len(got), count)
			}
			for i, r := range got {
				if r.Err != nil {
					t.Fatalf("item %d unexpected error: %v", i, r.Err)
				}
				if r.Pin.Route.Slug != "stores" || r.Pin.Target.ID != base.TargetID || r.Pin.Invocation.Slot.ID != base.SlotID {
					t.Fatalf("item %d mismatch: %+v", i, r.Pin)
				}
			}

			// Verify sequential resolvePin issues 3*count queries for comparison.
			qSeq, _ := fixturePinData()
			qSeq.providerRevs, qSeq.routeRevs, qSeq.creds = q.providerRevs, q.routeRevs, q.creds
			for _, item := range items[:min(count, 20)] {
				if _, err := resolvePin(ctx, qSeq, item, "vector_store"); err != nil {
					t.Fatalf("resolvePin: %v", err)
				}
			}
			wantSeq := 3 * min(count, 20)
			if qSeq.queries != wantSeq {
				t.Fatalf("sequential resolvePin issued %d queries, want %d", qSeq.queries, wantSeq)
			}
		})
	}
}

func TestResolvePinBatchErrorParity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q, base := fixturePinData()
	revokedCred := uuid.NewString()
	revokedProvRevID := uuid.NewString()
	revokedSlotID := uuid.NewString()
	q.providerRevs[revokedProvRevID] = []any{
		revokedProvRevID, base.ProviderID,
		[]byte(`{"kind":"openai","base_url":"https://api.openai.com/v1","credential_source":"managed","profile_id":"openai","profile_revision":"1"}`),
		[]byte(`[{"upstream_model":"gpt-4o","enabled":true}]`),
		[]byte(fmt.Sprintf(`[{"id":%q,"credential_id":%q,"enabled":true}]`, revokedSlotID, revokedCred)),
		"openai-revoked", "active", nil, nil,
	}
	q.creds[revokedCred] = true

	missingProv := *base
	missingProv.ProviderRevisionID = uuid.NewString()

	wrongProvID := *base
	wrongProvID.ProviderID = uuid.NewString()

	missingRoute := *base
	missingRoute.RouteRevisionID = uuid.NewString()

	wrongSlug := *base
	wrongSlug.RouteSlug = "other"

	wrongTarget := *base
	wrongTarget.TargetID = uuid.NewString()

	revoked := *base
	revoked.ProviderRevisionID = revokedProvRevID
	revoked.SlotID = revokedSlotID
	revoked.CredentialID = &revokedCred

	cases := []struct {
		name    string
		res     *Resource
		op      string
		wantErr error
	}{
		{"valid", base, "vector_store", nil},
		{"missing_provider_rev", &missingProv, "vector_store", ErrNoRows},
		{"wrong_provider_id", &wrongProvID, "vector_store", ErrNoRows},
		{"missing_route_rev", &missingRoute, "vector_store", ErrNoRows},
		{"wrong_route_slug", &wrongSlug, "vector_store", ErrNoRows},
		{"disallowed_op", base, "fine_tuning", ErrNoRows},
		{"wrong_target", &wrongTarget, "vector_store", ErrNoRows},
		{"revoked_credential", &revoked, "vector_store", ErrUnavailable},
	}

	items := make([]*Resource, len(cases))
	for i, tc := range cases {
		items[i] = tc.res
	}
	// Resolve with "vector_store" for all items except disallowed_op tested separately.
	got, err := resolvePinBatch(ctx, q, items, "vector_store")
	if err != nil {
		t.Fatalf("resolvePinBatch: %v", err)
	}
	for i, tc := range cases {
		if tc.op != "vector_store" {
			continue
		}
		if !errors.Is(got[i].Err, tc.wantErr) {
			t.Errorf("%s: batch err = %v, want %v", tc.name, got[i].Err, tc.wantErr)
		}
		_, seqErr := resolvePin(ctx, q, tc.res, tc.op)
		if !errors.Is(seqErr, tc.wantErr) {
			t.Errorf("%s: seq err = %v, want %v", tc.name, seqErr, tc.wantErr)
		}
	}
	disallowed, err := resolvePinBatch(ctx, q, []*Resource{base}, "fine_tuning")
	if err != nil || !errors.Is(disallowed[0].Err, ErrNoRows) {
		t.Fatalf("disallowed_op: got (%v, %v), want ErrNoRows", disallowed, err)
	}
}

func BenchmarkResolvePin(b *testing.B) {
	ctx := b.Context()
	for _, count := range []int{20, 100, 1000} {
		q, base := fixturePinData()
		items := make([]*Resource, count)
		for i := range items {
			cp := *base
			items[i] = &cp
		}
		b.Run(fmt.Sprintf("sequential/items=%d", count), func(b *testing.B) {
			q.queries = 0
			b.ResetTimer()
			for b.Loop() {
				for _, item := range items {
					if _, err := resolvePin(ctx, q, item, "vector_store"); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.ReportMetric(float64(q.queries)/float64(b.N), "queries/op")
		})
		b.Run(fmt.Sprintf("batched/items=%d", count), func(b *testing.B) {
			q.queries = 0
			b.ResetTimer()
			for b.Loop() {
				if _, err := resolvePinBatch(ctx, q, items, "vector_store"); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(q.queries)/float64(b.N), "queries/op")
		})
	}
}

func TestWildcardGenerationPinChecksPublicAndUpstreamNames(t *testing.T) {
	t.Parallel()
	q, res := fixturePinData()
	res.RouteSlug, res.Kind = "team/*", KindResponse
	revision := q.routeRevs[res.RouteRevisionID]
	revision[2], revision[4] = res.RouteSlug, []byte(`["generation"]`)
	for _, tc := range []struct {
		pattern, public, want string
		reject                bool
	}{
		{"gpt-*", "", "team/4o", false}, // Legacy record with a reversible mapping.
		{"gpt-4o", "", "", false},       // A fixed legacy target cannot prove its alias.
		{"gpt-4o", "team/alias", "team/alias", false},
		{"gpt-*", "team/other", "", true},
		{"gpt-*", "other/4o", "", true},
		{"gpt-4o", "team/../x", "", true},
		{"other-*", "team/4o", "", true},
	} {
		revision[7] = []byte(fmt.Sprintf(`[{"id":%q,"provider_id":%q,"provider_model":%q,"timeout_ms":5000}]`, res.TargetID, res.ProviderID, tc.pattern))
		res.Metadata = []byte(fmt.Sprintf(`{"upstream_model":"gpt-4o","public_model":%q}`, tc.public))
		pin, err := resolvePin(t.Context(), q, res, "generation")
		if tc.reject {
			if !errors.Is(err, ErrNoRows) {
				t.Errorf("pattern %q, public %q: expected rejection, got %v", tc.pattern, tc.public, err)
			}
		} else if err != nil || pin.PublicModel != tc.want || pin.Target.ProviderModel != "gpt-4o" {
			t.Errorf("pattern %q, public %q: restored %q / %q, error %v", tc.pattern, tc.public, pin.PublicModel, pin.Target.ProviderModel, err)
		}
	}
}

func TestWildcardBatchPinRestoresEachStoredModel(t *testing.T) {
	t.Parallel()
	q, base := fixturePinData()
	base.RouteSlug, base.Kind = "team/*", KindStrictFile
	revision := q.routeRevs[base.RouteRevisionID]
	revision[2], revision[4] = base.RouteSlug, []byte(`["batch"]`)
	revision[7] = []byte(fmt.Sprintf(`[{"id":%q,"provider_id":%q,"provider_model":"gpt-*","timeout_ms":5000}]`, base.TargetID, base.ProviderID))
	revision[11] = []byte(`{"mode":"strict"}`)
	q.providerRevs[base.ProviderRevisionID][3] = []byte(`[
		{"upstream_model":"gpt-a","capabilities":[{"operation":"batch","surface":"openai","mode":"unary","source":"declared"}]},
		{"upstream_model":"gpt-b","capabilities":[{"operation":"batch","surface":"openai","mode":"unary","source":"certified"}]}
	]`)
	models := []string{"gpt-a", "gpt-b", "", "gpt-*", "gpt-../a", "other", "gpt-unknown"}
	var items []*Resource
	for _, model := range models {
		r := *base
		r.Metadata = []byte(fmt.Sprintf(`{"upstream_model":%q}`, model))
		items = append(items, &r)
	}
	items[1].Kind = KindStrictBatch
	results, err := resolvePinBatch(t.Context(), q, items, "batch")
	if err != nil {
		t.Fatal(err)
	}
	for i, result := range results {
		single, err := resolvePin(t.Context(), q, items[i], "batch")
		if i >= 2 {
			if !errors.Is(err, ErrNoRows) || !errors.Is(result.Err, ErrNoRows) {
				t.Errorf("accepted invalid model %q, errors = %v / %v", models[i], err, result.Err)
			}
			continue
		}
		if err != nil || result.Err != nil {
			t.Fatalf("model %q, errors = %v / %v", models[i], err, result.Err)
		}
		for _, pin := range []ResolvedPin{single, result.Pin} {
			if pin.PublicModel != "team/"+strings.TrimPrefix(models[i], "gpt-") {
				t.Errorf("model %q public name %q", models[i], pin.PublicModel)
			}
			if pin.Target.ProviderModel != models[i] || pin.Invocation.Model != models[i] || pin.Route.Targets[0].ProviderModel != models[i] || pin.Route.Slug != base.RouteSlug {
				t.Errorf("model %q restored as %q / %q / %q", models[i], pin.Target.ProviderModel, pin.Invocation.Model, pin.Route.Targets[0].ProviderModel)
			}
		}
	}
}
