package credential

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type fakeSecret struct {
	purpose    secrets.SealPurpose
	keyVersion int
	ciphertext []byte
	expired    bool
}

type fakeCredentialDB struct {
	queries atomic.Int64
	owners  map[string]*string
	secrets map[string]fakeSecret
}

func (db *fakeCredentialDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.queries.Add(1)
	switch {
	case strings.Contains(sql, "FROM olp.guardrail_credentials WHERE id=$1"):
		id := args[0].(string)
		owner, ok := db.owners[id]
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

func (db *fakeCredentialDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	switch {
	case strings.Contains(sql, "FROM olp.guardrail_credentials WHERE id=ANY($1::uuid[])"):
		ids := args[0].([]string)
		var rows [][]any
		for _, id := range ids {
			if owner, ok := db.owners[id]; ok {
				rows = append(rows, []any{id, owner})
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
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return nil }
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
		case *[]byte:
			*d = bytes.Clone(src[i].([]byte))
		default:
			return fmt.Errorf("unsupported scan dest %T", dest[i])
		}
	}
	return nil
}

func newTestKeyRing(t *testing.T) *secrets.KeyRing {
	t.Helper()
	ring, err := secrets.ParseRingWithUnwrapper(t.Context(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32)), nil)
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func TestLoadBatchQueriesAndParity(t *testing.T) {
	t.Parallel()
	keys := newTestKeyRing(t)
	installation := uuid.NewString()
	db := &fakeCredentialDB{
		owners:  map[string]*string{},
		secrets: map[string]fakeSecret{},
	}

	var refs []guardrails.CredentialRef
	expected := map[string][]byte{}
	for i := range 20 {
		projID := uuid.NewString()
		credID := uuid.NewString()
		plain := fmt.Appendf(nil, "guardrail-secret-%d", i)
		ct, err := keys.Seal(installation, secrets.GuardrailCredential, credID, plain)
		if err != nil {
			t.Fatal(err)
		}
		db.owners[credID] = &projID
		db.secrets[credID] = fakeSecret{purpose: secrets.GuardrailCredential, keyVersion: keys.Active, ciphertext: ct}
		refs = append(refs, guardrails.CredentialRef{ProjectID: projID, ID: credID})
		expected[credID] = plain
	}

	// Empty batch executes 0 SQL queries.
	empty, err := LoadBatch(t.Context(), db, keys, installation, nil)
	if err != nil {
		t.Fatalf("empty LoadBatch failed: %v", err)
	}
	if len(empty) != 0 || db.queries.Load() != 0 {
		t.Fatalf("empty LoadBatch returned %d items with %d queries, want 0/0", len(empty), db.queries.Load())
	}

	// 20 credentials execute exactly 2 SQL queries (1 ownership + 1 ReadBatch).
	got, err := LoadBatch(t.Context(), db, keys, installation, refs)
	if err != nil {
		t.Fatalf("LoadBatch failed: %v", err)
	}
	if queries := db.queries.Load(); queries != 2 {
		t.Fatalf("LoadBatch executed %d SQL queries for 20 credentials, want 2", queries)
	}
	if len(got) != len(expected) {
		t.Fatalf("LoadBatch returned %d secrets, want %d", len(got), len(expected))
	}
	for id, want := range expected {
		if !bytes.Equal(got[id], want) {
			t.Fatalf("secret %s = %q, want %q", id, got[id], want)
		}
	}

	// Single-item Load remains intact and returns matching secrets.
	single, err := Load(t.Context(), db, keys, installation, refs[0].ProjectID, refs[0].ID)
	if err != nil || !bytes.Equal(single, expected[refs[0].ID]) {
		t.Fatalf("Load = (%q, %v), want (%q, nil)", single, err, expected[refs[0].ID])
	}
}

func TestLoadBatchErrorParityWithLoad(t *testing.T) {
	t.Parallel()
	keys := newTestKeyRing(t)
	installation := uuid.NewString()

	makeDB := func() (*fakeCredentialDB, []guardrails.CredentialRef) {
		db := &fakeCredentialDB{
			owners:  map[string]*string{},
			secrets: map[string]fakeSecret{},
		}
		var refs []guardrails.CredentialRef
		for i := range 2 {
			projID := uuid.NewString()
			credID := uuid.NewString()
			ct, err := keys.Seal(installation, secrets.GuardrailCredential, credID, fmt.Appendf(nil, "secret-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			db.owners[credID] = &projID
			db.secrets[credID] = fakeSecret{purpose: secrets.GuardrailCredential, keyVersion: keys.Active, ciphertext: ct}
			refs = append(refs, guardrails.CredentialRef{ProjectID: projID, ID: credID})
		}
		return db, refs
	}

	cases := []struct {
		name   string
		mutate func(*fakeCredentialDB, []guardrails.CredentialRef)
	}{
		{
			name: "missing owner row",
			mutate: func(db *fakeCredentialDB, refs []guardrails.CredentialRef) {
				delete(db.owners, refs[1].ID)
			},
		},
		{
			name: "null project_id",
			mutate: func(db *fakeCredentialDB, refs []guardrails.CredentialRef) {
				db.owners[refs[1].ID] = nil
			},
		},
		{
			name: "mismatched project owner",
			mutate: func(db *fakeCredentialDB, refs []guardrails.CredentialRef) {
				other := uuid.NewString()
				db.owners[refs[1].ID] = &other
			},
		},
		{
			name: "missing secret row",
			mutate: func(db *fakeCredentialDB, refs []guardrails.CredentialRef) {
				delete(db.secrets, refs[1].ID)
			},
		},
		{
			name: "expired secret row",
			mutate: func(db *fakeCredentialDB, refs []guardrails.CredentialRef) {
				row := db.secrets[refs[1].ID]
				row.expired = true
				db.secrets[refs[1].ID] = row
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, refs := makeDB()
			tc.mutate(db, refs)
			_, wantErr := Load(t.Context(), db, keys, installation, refs[1].ProjectID, refs[1].ID)
			_, gotErr := LoadBatch(t.Context(), db, keys, installation, refs)
			if wantErr == nil || gotErr == nil || gotErr.Error() != wantErr.Error() {
				t.Fatalf("LoadBatch err = %v, want %v", gotErr, wantErr)
			}
		})
	}
}
