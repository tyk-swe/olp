package database

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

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
