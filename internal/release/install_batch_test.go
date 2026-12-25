package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/network"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

type fakeSecretRow struct {
	purpose    secrets.SealPurpose
	keyVersion int
	ciphertext []byte
	expired    bool
}

type fakeReleaseDB struct {
	queries          atomic.Int64
	externalRefs     map[string][]byte
	networkOwners    map[string]string
	guardrailOwners  map[string]*string
	grantGenerations map[string]int64
	secrets          map[string]fakeSecretRow
}

func newFakeReleaseDB() *fakeReleaseDB {
	return &fakeReleaseDB{
		externalRefs:     map[string][]byte{},
		networkOwners:    map[string]string{},
		guardrailOwners:  map[string]*string{},
		grantGenerations: map[string]int64{},
		secrets:          map[string]fakeSecretRow{},
	}
}

func (db *fakeReleaseDB) reset()       { db.queries.Store(0) }
func (db *fakeReleaseDB) count() int64 { return db.queries.Load() }

func (db *fakeReleaseDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.queries.Add(1)
	switch {
	case strings.Contains(sql, "FROM olp.provider_network_credentials WHERE id=$1"):
		id := args[0].(string)
		owner, ok := db.networkOwners[id]
		if !ok {
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{values: []any{owner}}
	case strings.Contains(sql, "FROM olp.guardrail_credentials WHERE id=$1"):
		id := args[0].(string)
		owner, ok := db.guardrailOwners[id]
		if !ok {
			return fakeRow{err: pgx.ErrNoRows}
		}
		if owner == nil {
			return fakeRow{err: errors.New("cannot scan NULL into string")}
		}
		return fakeRow{values: []any{*owner}}
	case strings.Contains(sql, "FROM olp.secrets WHERE id=$1"):
		id := args[0].(string)
		purpose := args[1].(secrets.SealPurpose)
		row, ok := db.secrets[id]
		if !ok || row.purpose != purpose || row.expired {
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{values: []any{row.keyVersion, row.ciphertext}}
	default:
		return fakeRow{err: fmt.Errorf("unexpected QueryRow SQL: %s", sql)}
	}
}

func (db *fakeReleaseDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	switch {
	case strings.Contains(sql, "FROM olp.provider_credentials WHERE id=ANY($1::uuid[])"):
		ids := args[0].([]string)
		var rows [][]any
		for _, id := range ids {
			if data, ok := db.externalRefs[id]; ok {
				rows = append(rows, []any{id, data})
			}
		}
		return &fakeRows{rows: rows}, nil
	case strings.Contains(sql, "FROM olp.provider_network_credentials WHERE id=ANY($1::uuid[])"):
		ids := args[0].([]string)
		var rows [][]any
		for _, id := range ids {
			if owner, ok := db.networkOwners[id]; ok {
				rows = append(rows, []any{id, owner})
			}
		}
		return &fakeRows{rows: rows}, nil
	case strings.Contains(sql, "FROM olp.guardrail_credentials WHERE id=ANY($1::uuid[])"):
		ids := args[0].([]string)
		var rows [][]any
		for _, id := range ids {
			if owner, ok := db.guardrailOwners[id]; ok {
				rows = append(rows, []any{id, owner})
			}
		}
		return &fakeRows{rows: rows}, nil
	case strings.Contains(sql, "FROM olp.provider_grants WHERE credential_id=ANY($1::uuid[])"):
		ids := args[0].([]string)
		var rows [][]any
		for _, id := range ids {
			if gen, ok := db.grantGenerations[id]; ok {
				rows = append(rows, []any{id, gen})
			}
		}
		return &fakeRows{rows: rows}, nil
	case strings.Contains(sql, "FROM olp.secrets WHERE id=ANY($1::uuid[])"):
		ids := args[0].([]string)
		purpose := args[1].(secrets.SealPurpose)
		var rows [][]any
		for _, id := range ids {
			row, ok := db.secrets[id]
			if !ok || row.purpose != purpose || row.expired {
				continue
			}
			rows = append(rows, []any{id, row.keyVersion, row.ciphertext})
		}
		return &fakeRows{rows: rows}, nil
	default:
		return nil, fmt.Errorf("unexpected Query SQL: %s", sql)
	}
}

type fakeRow struct {
	values []any
	err    error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return assignScan(r.values, dest)
}

type fakeRows struct {
	pgx.Rows
	rows [][]any
	idx  int
	err  error
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return r.err }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRows) Scan(dest ...any) error { return assignScan(r.rows[r.idx-1], dest) }
func (r *fakeRows) Values() ([]any, error) { return r.rows[r.idx-1], nil }
func (r *fakeRows) RawValues() [][]byte    { return nil }
func (r *fakeRows) Conn() *pgx.Conn        { return nil }

func assignScan(src, dest []any) error {
	if len(src) != len(dest) {
		return fmt.Errorf("scan column mismatch: got %d, want %d", len(src), len(dest))
	}
	for i := range src {
		switch d := dest[i].(type) {
		case *string:
			*d = src[i].(string)
		case **string:
			*d = src[i].(*string)
		case *int:
			*d = src[i].(int)
		case *int64:
			*d = src[i].(int64)
		case *[]byte:
			*d = bytes.Clone(src[i].([]byte))
		default:
			return fmt.Errorf("unsupported scan dest %T", dest[i])
		}
	}
	return nil
}

func testKeyRing(tb testing.TB) *secrets.KeyRing {
	tb.Helper()
	ring, err := secrets.ParseRingWithUnwrapper(tb.Context(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32)), nil)
	if err != nil {
		tb.Fatal(err)
	}
	return ring
}

type multiCredentialFixture struct {
	manager       *Manager
	db            *fakeReleaseDB
	snapshot      *routing.Snapshot
	guardrailRefs []guardrails.CredentialRef
	expectedCreds map[string][]byte
	expectedGrant map[string]servedGrant
}

func newMultiCredentialFixture(tb testing.TB, networkCount, staticSlotCount, guardrailCount, grantCount int) *multiCredentialFixture {
	tb.Helper()
	keys := testKeyRing(tb)
	installation := uuid.NewString()
	db := newFakeReleaseDB()
	snapshot := &routing.Snapshot{
		Providers: map[string]routing.Provider{},
		Routes:    map[string]routing.Route{},
	}
	expectedCreds := map[string][]byte{}
	expectedGrant := map[string]servedGrant{}

	sealSecret := func(id string, purpose secrets.SealPurpose, plain []byte) {
		ct, err := keys.Seal(installation, purpose, id, plain)
		if err != nil {
			tb.Fatal(err)
		}
		db.secrets[id] = fakeSecretRow{purpose: purpose, keyVersion: keys.Active, ciphertext: ct}
	}

	// Providers with network credentials and static slots.
	maxStatic := max(networkCount, staticSlotCount)
	for i := range maxStatic {
		provID := uuid.NewString()
		prov := routing.Provider{
			ID:       provID,
			Name:     fmt.Sprintf("static-%d", i),
			Enabled:  true,
			Identity: config.Identity[string]{AuthMode: connectors.AuthAPIKey},
		}
		if i < networkCount {
			netCredID := uuid.NewString()
			plain := fmt.Appendf(nil, "net-secret-%d", i)
			db.networkOwners[netCredID] = provID
			sealSecret(netCredID, secrets.ProviderCredential, plain)
			prov.Network = &network.Options{CredentialID: netCredID}
			expectedCreds[netCredID] = plain
		}
		if i < staticSlotCount {
			slotCredID := uuid.NewString()
			plain := fmt.Appendf(nil, "slot-secret-%d", i)
			sealSecret(slotCredID, secrets.ProviderCredential, plain)
			prov.Slots = append(prov.Slots, routing.Slot{
				ID:           uuid.NewString(),
				Name:         fmt.Sprintf("slot-%d", i),
				Enabled:      true,
				Weight:       1,
				CredentialID: &slotCredID,
			})
			expectedCreds[slotCredID] = plain
		}
		snapshot.Providers[provID] = prov
	}

	// Grant providers.
	for i := range grantCount {
		provID := uuid.NewString()
		grantCredID := uuid.NewString()
		plain := fmt.Appendf(nil, "grant-token-%d", i)
		gen := int64(i + 1)
		db.grantGenerations[grantCredID] = gen
		sealSecret(grantCredID, secrets.ProviderCredential, plain)
		snapshot.Providers[provID] = routing.Provider{
			ID:       provID,
			Name:     fmt.Sprintf("grant-%d", i),
			Enabled:  true,
			Identity: config.Identity[string]{AuthMode: connectors.AuthGrant},
			Slots: []routing.Slot{{
				ID:           uuid.NewString(),
				Name:         fmt.Sprintf("grant-slot-%d", i),
				Enabled:      true,
				Weight:       1,
				CredentialID: &grantCredID,
			}},
		}
		expectedGrant[grantCredID] = servedGrant{generation: gen, secret: plain}
	}

	// Guardrail credentials.
	var refs []guardrails.CredentialRef
	for i := range guardrailCount {
		projID := uuid.NewString()
		credID := uuid.NewString()
		plain := fmt.Appendf(nil, "guardrail-secret-%d", i)
		db.guardrailOwners[credID] = &projID
		sealSecret(credID, secrets.GuardrailCredential, plain)
		refs = append(refs, guardrails.CredentialRef{ProjectID: projID, ID: credID})
		expectedCreds[credID] = plain
	}

	m := NewManager(ManagerConfig{
		Installation: installation,
		Keys:         keys,
	})
	return &multiCredentialFixture{
		manager:       m,
		db:            db,
		snapshot:      snapshot,
		guardrailRefs: refs,
		expectedCreds: expectedCreds,
		expectedGrant: expectedGrant,
	}
}

func (f *multiCredentialFixture) newCandidate() *releaseCandidate {
	return &releaseCandidate{
		release: &Release{
			ID:          uuid.NewString(),
			Sequence:    1,
			snapshot:    f.snapshot.ReadOnly(),
			credentials: map[string][]byte{},
		},
	}
}

func BenchmarkReadReleaseMaterial(b *testing.B) {
	f := newMultiCredentialFixture(b, 20, 20, 20, 20)
	ctx := b.Context()
	f.db.reset()
	b.ResetTimer()
	for range b.N {
		candidate := f.newCandidate()
		if err := f.manager.readReleaseMaterialTx(ctx, f.db, f.snapshot, candidate, nil, f.guardrailRefs); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(f.db.count())/float64(b.N), "queries/op")
}

func TestReadReleaseMaterialQueryCountConstant(t *testing.T) {
	t.Parallel()
	f := newMultiCredentialFixture(t, 20, 20, 20, 20)
	candidate := f.newCandidate()
	f.db.reset()
	if err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, candidate, nil, f.guardrailRefs); err != nil {
		t.Fatalf("readReleaseMaterialTx failed: %v", err)
	}
	if queries := f.db.count(); queries > 7 {
		t.Fatalf("readReleaseMaterialTx executed %d SQL queries for 20/20/20/20 credentials, want <= 7", queries)
	}
	if len(candidate.release.credentials) != len(f.expectedCreds) {
		t.Fatalf("loaded %d static/network/guardrail credentials, want %d", len(candidate.release.credentials), len(f.expectedCreds))
	}
	for id, want := range f.expectedCreds {
		if got := candidate.release.credentials[id]; !bytes.Equal(got, want) {
			t.Fatalf("credential %s = %q, want %q", id, got, want)
		}
	}
	if len(candidate.grants) != len(f.expectedGrant) {
		t.Fatalf("loaded %d grants, want %d", len(candidate.grants), len(f.expectedGrant))
	}
	for id, want := range f.expectedGrant {
		got, ok := candidate.grants[id]
		if !ok || got.generation != want.generation || !bytes.Equal(got.secret, want.secret) {
			t.Fatalf("grant %s = %+v, want %+v", id, got, want)
		}
	}
}

func TestReadReleaseMaterialOwnershipAndMissingSecretParity(t *testing.T) {
	t.Parallel()

	t.Run("mismatched network credential owner", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 2, 0, 0, 0)
		var targetProvID, targetCredID string
		for provID, p := range f.snapshot.Providers {
			targetProvID = provID
			targetCredID = p.Network.CredentialID
			break
		}
		f.db.networkOwners[targetCredID] = uuid.NewString()
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, nil)
		want := fmt.Sprintf("provider %s network credential unavailable", targetProvID)
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})

	t.Run("missing network credential owner", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 2, 0, 0, 0)
		var targetProvID, targetCredID string
		for provID, p := range f.snapshot.Providers {
			targetProvID = provID
			targetCredID = p.Network.CredentialID
			break
		}
		delete(f.db.networkOwners, targetCredID)
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, nil)
		want := fmt.Sprintf("provider %s network credential unavailable", targetProvID)
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})

	t.Run("expired network credential secret", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 2, 0, 0, 0)
		var targetProvID, targetCredID string
		for provID, p := range f.snapshot.Providers {
			targetProvID = provID
			targetCredID = p.Network.CredentialID
			break
		}
		row := f.db.secrets[targetCredID]
		row.expired = true
		f.db.secrets[targetCredID] = row
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, nil)
		want := fmt.Sprintf("provider %s network credential unavailable", targetProvID)
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})

	t.Run("missing static slot secret", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 0, 2, 0, 0)
		var targetProvID, targetCredID string
		for provID, p := range f.snapshot.Providers {
			targetProvID = provID
			targetCredID = *p.Slots[0].CredentialID
			break
		}
		delete(f.db.secrets, targetCredID)
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, nil)
		want := fmt.Sprintf("credential %s for provider %s: %v", targetCredID, targetProvID, pgx.ErrNoRows)
		if err == nil || err.Error() != want || !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want %q (pgx.ErrNoRows)", err, want)
		}
	})

	t.Run("expired static slot secret", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 0, 2, 0, 0)
		var targetProvID, targetCredID string
		for provID, p := range f.snapshot.Providers {
			targetProvID = provID
			targetCredID = *p.Slots[0].CredentialID
			break
		}
		row := f.db.secrets[targetCredID]
		row.expired = true
		f.db.secrets[targetCredID] = row
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, nil)
		want := fmt.Sprintf("credential %s for provider %s: %v", targetCredID, targetProvID, pgx.ErrNoRows)
		if err == nil || err.Error() != want || !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want %q (pgx.ErrNoRows)", err, want)
		}
	})

	t.Run("mismatched guardrail project owner", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 0, 0, 2, 0)
		wrongProj := uuid.NewString()
		f.db.guardrailOwners[f.guardrailRefs[0].ID] = &wrongProj
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, f.guardrailRefs)
		want := "guardrail credential boundary mismatch"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})

	t.Run("missing guardrail secret", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 0, 0, 2, 0)
		delete(f.db.secrets, f.guardrailRefs[0].ID)
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, f.guardrailRefs)
		want := "guardrail credential unavailable"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})

	t.Run("missing grant secret", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 0, 0, 0, 2)
		var targetCredID string
		for credID := range f.expectedGrant {
			targetCredID = credID
			break
		}
		delete(f.db.secrets, targetCredID)
		err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, f.newCandidate(), nil, nil)
		want := fmt.Sprintf("grant of credential %s: %v", targetCredID, pgx.ErrNoRows)
		if err == nil || err.Error() != want || !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want %q (pgx.ErrNoRows)", err, want)
		}
	})

	t.Run("external and AuthGrant slot credentials are excluded from static credentials", func(t *testing.T) {
		f := newMultiCredentialFixture(t, 0, 2, 0, 2)
		var externalCredID string
		for _, p := range f.snapshot.Providers {
			if p.AuthMode == connectors.AuthAPIKey {
				externalCredID = *p.Slots[0].CredentialID
				break
			}
		}
		f.db.externalRefs[externalCredID] = []byte(`{"store":"aws","secret_id":"s1","region":"us-east-1","version":"latest"}`)
		delete(f.db.secrets, externalCredID) // Must not be read from olp.secrets.

		candidate := f.newCandidate()
		if err := f.manager.readReleaseMaterialTx(t.Context(), f.db, f.snapshot, candidate, nil, nil); err != nil {
			t.Fatalf("readReleaseMaterialTx failed: %v", err)
		}
		if _, ok := candidate.release.credentials[externalCredID]; ok {
			t.Fatalf("external credential %s should not be loaded into release.credentials", externalCredID)
		}
		if _, ok := candidate.release.references[externalCredID]; !ok {
			t.Fatalf("external credential %s missing from release.references", externalCredID)
		}
		for grantCredID := range f.expectedGrant {
			if _, ok := candidate.release.credentials[grantCredID]; ok {
				t.Fatalf("AuthGrant credential %s should not be loaded into release.credentials", grantCredID)
			}
		}
	})
}

func TestReadGrantsCacheAndBatching(t *testing.T) {
	t.Parallel()
	f := newMultiCredentialFixture(t, 0, 0, 0, 10)
	providers := grantProviders(f.snapshot.ReadOnly())

	// Cold read: 1 ReadGrantGenerations + 1 ReadBatch = 2 queries.
	f.db.reset()
	served, err := f.manager.readGrants(t.Context(), f.db, providers, nil)
	if err != nil {
		t.Fatalf("cold readGrants failed: %v", err)
	}
	if queries := f.db.count(); queries != 2 {
		t.Fatalf("cold readGrants executed %d SQL queries for 10 grants, want 2", queries)
	}
	if len(served) != 10 {
		t.Fatalf("cold readGrants returned %d grants, want 10", len(served))
	}

	// Unchanged generations: only 1 ReadGrantGenerations query, 0 ReadBatch queries.
	known := maps.Clone(served)
	f.db.reset()
	cached, err := f.manager.readGrants(t.Context(), f.db, providers, known)
	if err != nil {
		t.Fatalf("cached readGrants failed: %v", err)
	}
	if queries := f.db.count(); queries != 1 {
		t.Fatalf("cached readGrants executed %d SQL queries, want 1 (skipping ReadBatch)", queries)
	}
	for id, want := range known {
		got := cached[id]
		if got.generation != want.generation || !bytes.Equal(got.secret, want.secret) {
			t.Fatalf("cached grant %s mismatch", id)
		}
	}

	// Rotate 4 grants together: 1 ReadGrantGenerations + 1 ReadBatch = 2 queries.
	rotated := 0
	rotatedSecrets := map[string][]byte{}
	for credID := range providers {
		if rotated >= 4 {
			break
		}
		f.db.grantGenerations[credID]++
		plain := fmt.Appendf(nil, "rotated-token-%d", rotated)
		ct, err := f.manager.keys.Seal(f.manager.installation, secrets.ProviderCredential, credID, plain)
		if err != nil {
			t.Fatal(err)
		}
		f.db.secrets[credID] = fakeSecretRow{purpose: secrets.ProviderCredential, keyVersion: f.manager.keys.Active, ciphertext: ct}
		rotatedSecrets[credID] = plain
		rotated++
	}
	f.db.reset()
	afterRotate, err := f.manager.readGrants(t.Context(), f.db, providers, known)
	if err != nil {
		t.Fatalf("rotated readGrants failed: %v", err)
	}
	if queries := f.db.count(); queries != 2 {
		t.Fatalf("rotated readGrants executed %d SQL queries for 4 rotated grants, want 2", queries)
	}
	for credID, want := range rotatedSecrets {
		got := afterRotate[credID]
		if got.generation != f.db.grantGenerations[credID] || !bytes.Equal(got.secret, want) {
			t.Fatalf("rotated grant %s = (%d, %q), want (%d, %q)", credID, got.generation, got.secret, f.db.grantGenerations[credID], want)
		}
	}
}
