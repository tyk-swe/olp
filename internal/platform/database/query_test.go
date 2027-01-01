package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type stubQueryer struct {
	rows     pgx.Rows
	queryErr error
	gotSQL   string
	gotArgs  []any
}

func (s *stubQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.gotSQL = sql
	s.gotArgs = args
	if s.queryErr != nil {
		return nil, s.queryErr
	}
	return s.rows, nil
}

func (s *stubQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	panic("unexpected QueryRow call")
}

type stubRows struct {
	pgx.Rows
	pairs   [][2]string
	index   int
	scanErr map[int]error
	rowsErr error
	closed  bool
}

func (r *stubRows) Next() bool {
	if r.closed || r.index >= len(r.pairs) {
		return false
	}
	r.index++
	return true
}

func (r *stubRows) Scan(dest ...any) error {
	rowIdx := r.index - 1
	if err := r.scanErr[rowIdx]; err != nil {
		return err
	}
	if len(dest) != 2 {
		return fmt.Errorf("expected 2 scan destinations, got %d", len(dest))
	}
	*dest[0].(*string) = r.pairs[rowIdx][0]
	*dest[1].(*string) = r.pairs[rowIdx][1]
	return nil
}

func (r *stubRows) Err() error {
	return r.rowsErr
}

func (r *stubRows) Close() {
	r.closed = true
}

func TestQueryStringMap(t *testing.T) {
	t.Run("populated rows", func(t *testing.T) {
		rows := &stubRows{
			pairs: [][2]string{
				{"id-1", "alpha"},
				{"id-2", "beta"},
			},
		}
		db := &stubQueryer{rows: rows}

		got, err := QueryStringMap(t.Context(), db, "SELECT id,name FROM items WHERE org=$1", "org-1")
		if err != nil {
			t.Fatalf("QueryStringMap returned error: %v", err)
		}
		want := map[string]string{"id-1": "alpha", "id-2": "beta"}
		if !maps.Equal(got, want) {
			t.Fatalf("QueryStringMap() = %v, want %v", got, want)
		}
		if db.gotSQL != "SELECT id,name FROM items WHERE org=$1" {
			t.Fatalf("unexpected sql: %q", db.gotSQL)
		}
		if !slices.Equal(db.gotArgs, []any{"org-1"}) {
			t.Fatalf("unexpected args: %v", db.gotArgs)
		}
		if !rows.closed {
			t.Fatalf("expected rows to be closed")
		}
	})

	t.Run("empty results", func(t *testing.T) {
		rows := &stubRows{}
		db := &stubQueryer{rows: rows}

		got, err := QueryStringMap(t.Context(), db, "SELECT id,name FROM items")
		if err != nil {
			t.Fatalf("QueryStringMap returned error: %v", err)
		}
		if got == nil {
			t.Fatalf("expected non-nil empty map")
		}
		if len(got) != 0 {
			t.Fatalf("expected empty map, got %v", got)
		}
		if !rows.closed {
			t.Fatalf("expected rows to be closed")
		}
	})

	t.Run("query error", func(t *testing.T) {
		queryErr := errors.New("connection failed")
		db := &stubQueryer{queryErr: queryErr}

		got, err := QueryStringMap(t.Context(), db, "SELECT id,name FROM items")
		if !errors.Is(err, queryErr) {
			t.Fatalf("QueryStringMap error = %v, want %v", err, queryErr)
		}
		if got != nil {
			t.Fatalf("expected nil map on error, got %v", got)
		}
	})

	t.Run("scan error", func(t *testing.T) {
		scanErr := errors.New("scan failed")
		rows := &stubRows{
			pairs: [][2]string{
				{"id-1", "alpha"},
				{"id-2", "beta"},
			},
			scanErr: map[int]error{1: scanErr},
		}
		db := &stubQueryer{rows: rows}

		got, err := QueryStringMap(t.Context(), db, "SELECT id,name FROM items")
		if !errors.Is(err, scanErr) {
			t.Fatalf("QueryStringMap error = %v, want %v", err, scanErr)
		}
		if got != nil {
			t.Fatalf("expected nil map on error, got %v", got)
		}
		if !rows.closed {
			t.Fatalf("expected rows to be closed on scan error")
		}
	})

	t.Run("rows error", func(t *testing.T) {
		rowsErr := errors.New("stream interrupted")
		rows := &stubRows{
			pairs:   [][2]string{{"id-1", "alpha"}},
			rowsErr: rowsErr,
		}
		db := &stubQueryer{rows: rows}

		got, err := QueryStringMap(t.Context(), db, "SELECT id,name FROM items")
		if !errors.Is(err, rowsErr) {
			t.Fatalf("QueryStringMap error = %v, want %v", err, rowsErr)
		}
		if got != nil {
			t.Fatalf("expected nil map on error, got %v", got)
		}
		if !rows.closed {
			t.Fatalf("expected rows to be closed on rows error")
		}
	})

	t.Run("duplicate keys", func(t *testing.T) {
		rows := &stubRows{
			pairs: [][2]string{
				{"id-1", "first"},
				{"id-2", "second"},
				{"id-1", "latest"},
			},
		}
		db := &stubQueryer{rows: rows}

		got, err := QueryStringMap(t.Context(), db, "SELECT id,name FROM items")
		if err != nil {
			t.Fatalf("QueryStringMap returned error: %v", err)
		}
		want := map[string]string{"id-1": "latest", "id-2": "second"}
		if !maps.Equal(got, want) {
			t.Fatalf("QueryStringMap() = %v, want %v", got, want)
		}
		if !rows.closed {
			t.Fatalf("expected rows to be closed")
		}
	})
}

func TestSQLStateViolationHelpers(t *testing.T) {
	unique := fmt.Errorf("insert: %w", &pgconn.PgError{Code: "23505", ConstraintName: "projects_name"})
	fk := fmt.Errorf("delete: %w", &pgconn.PgError{Code: "23503", ConstraintName: "sinks_fk"})
	other := errors.New("boom")

	if !IsUniqueViolation(unique) {
		t.Fatalf("expected unique violation match without constraint filter")
	}
	if !IsUniqueViolation(unique, "other", "projects_name") {
		t.Fatalf("expected unique violation match with matching constraint")
	}
	if IsUniqueViolation(unique, "other") {
		t.Fatalf("unexpected unique violation match for non-matching constraint")
	}
	if IsUniqueViolation(fk) || IsUniqueViolation(other) {
		t.Fatalf("unexpected unique violation match for non-unique error")
	}

	if !IsForeignKeyViolation(fk) {
		t.Fatalf("expected foreign key violation match without constraint filter")
	}
	if !IsForeignKeyViolation(fk, "sinks_fk") {
		t.Fatalf("expected foreign key violation match with matching constraint")
	}
	if IsForeignKeyViolation(fk, "other") || IsForeignKeyViolation(unique) || IsForeignKeyViolation(other) {
		t.Fatalf("unexpected foreign key violation match")
	}
}
