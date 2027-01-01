package database

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const rollbackTimeout = 5 * time.Second

type Pagination struct {
	Limit  int
	Before string
}

func NotFoundOr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return problem.NotFound
	}
	return err
}

func IsUniqueViolation(err error, constraints ...string) bool {
	return isSQLState(err, "23505", constraints...)
}

func IsForeignKeyViolation(err error, constraints ...string) bool {
	return isSQLState(err, "23503", constraints...)
}

func IsCheckViolation(err error, constraints ...string) bool {
	return isSQLState(err, "23514", constraints...)
}

func isSQLState(err error, code string, constraints ...string) bool {
	pg, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pg.Code != code {
		return false
	}
	return len(constraints) == 0 || slices.Contains(constraints, pg.ConstraintName)
}

func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	_, err := WithTxValue(ctx, pool, func(tx pgx.Tx) (struct{}, error) {
		return struct{}{}, fn(tx)
	})
	return err
}

func WithTxValue[T any](ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer rollbackTx(ctx, tx)
	value, err := fn(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	return value, nil
}

func WithReadTxValue[T any](ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer rollbackTx(ctx, tx)
	return fn(tx)
}

func rollbackTx(ctx context.Context, tx pgx.Tx) {
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(rollbackCtx)
}

func QueryRows[T any](ctx context.Context, db Queryer, sql string, args ...any) ([]T, error) {
	return QueryRowsFunc(ctx, db, pgx.RowToStructByPos[T], sql, args...)
}

func QueryRowsByName[T any](ctx context.Context, db Queryer, sql string, args ...any) ([]T, error) {
	return QueryRowsFunc(ctx, db, pgx.RowToStructByName[T], sql, args...)
}

func QueryRowsFunc[T any](ctx context.Context, db Queryer, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

func QueryOne[T any](ctx context.Context, db Queryer, scan pgx.RowToFunc[T], sql string, args ...any) (T, error) {
	var zero T
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return zero, err
	}
	return pgx.CollectOneRow(rows, scan)
}

func QueryOneByName[T any](ctx context.Context, db Queryer, sql string, args ...any) (T, error) {
	return QueryOne(ctx, db, pgx.RowToStructByName[T], sql, args...)
}

func QueryJSON(ctx context.Context, db Queryer, sql string, args ...any) ([]map[string]any, error) {
	return QueryRowsFunc(ctx, db, jsonRow, sql, args...)
}

func QueryStringMap(ctx context.Context, db Queryer, sql string, args ...any) (map[string]string, error) {
	entries, err := QueryRowsFunc(ctx, db, func(row pgx.CollectableRow) ([2]string, error) {
		var key, value string
		err := row.Scan(&key, &value)
		return [2]string{key, value}, err
	}, sql, args...)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(entries))
	for _, entry := range entries {
		result[entry[0]] = entry[1]
	}
	return result, nil
}

func jsonRow(row pgx.CollectableRow) (map[string]any, error) {
	var document []byte
	if err := row.Scan(&document); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var item map[string]any
	err := decoder.Decode(&item)
	return item, err
}
