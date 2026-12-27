package adminlist

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
)

// Filters holds the common query filters shared by resource admin list endpoints.
type Filters struct {
	AllProjects bool
	Projects    []string
	APIKeyID    *uuid.UUID
	ProviderID  *uuid.UUID
	Route       *string
	State       *string
}

// Query holds the parsed filters and cursor pagination settings for a list request.
type Query struct {
	Filters Filters
	Cursor  *httpkit.TimeUUIDCursor
	Limit   int
}

// Columns specifies the SQL column or expression names used by AppendClauses.
type Columns struct {
	ProjectID  string
	APIKeyID   string
	ProviderID string
	Route      string
	State      string
	CreatedAt  string
	ID         string
}

// Predicate specifies an additional equality predicate ("AND <Column> = $N") for AppendClauses.
type Predicate struct {
	Column string
	Value  any
}

// Querier executes a SQL query returning pgx.Rows. *pgxpool.Pool satisfies this interface.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// NonemptyString returns a pointer to value if non-empty, or nil otherwise.
func NonemptyString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// ParseQuery parses the common list query parameters and project scope from an HTTP request.
func ParseQuery(r *http.Request, p authz.Principal) (Query, error) {
	query := r.URL.Query()
	apiKey, err := httpkit.OptionalUUID(query.Get("api_key_id"), "api_key_id", "Use an API key identifier.")
	if err != nil {
		return Query{}, err
	}
	provider, err := httpkit.OptionalUUID(query.Get("provider_id"), "provider_id", "Use a provider identifier.")
	if err != nil {
		return Query{}, err
	}
	page, err := httpkit.TimeUUIDPage(r)
	if err != nil {
		return Query{}, err
	}
	filters := Filters{
		AllProjects: p.AllProjects,
		Projects:    p.ProjectIDs(),
		APIKeyID:    apiKey,
		ProviderID:  provider,
		Route:       NonemptyString(query.Get("route")),
		State:       NonemptyString(query.Get("state")),
	}
	return Query{Filters: filters, Cursor: page.Cursor, Limit: page.Limit}, nil
}

// AppendClauses appends dynamic WHERE predicates, cursor filtering, and ORDER BY / LIMIT clauses
// to b (which should end with a WHERE clause such as "WHERE TRUE") and returns the bound SQL args.
func AppendClauses(b *strings.Builder, q Query, cols Columns, extra ...Predicate) []any {
	var args []any
	push := func(clause string, value any) {
		args = append(args, value)
		fmt.Fprintf(b, clause, len(args))
	}
	f := q.Filters
	if !f.AllProjects {
		push(" AND "+cols.ProjectID+" = ANY($%d::uuid[])", f.Projects)
	}
	if f.APIKeyID != nil {
		push(" AND "+cols.APIKeyID+" = $%d", *f.APIKeyID)
	}
	if f.ProviderID != nil {
		push(" AND "+cols.ProviderID+" = $%d", *f.ProviderID)
	}
	if f.Route != nil {
		push(" AND "+cols.Route+" = $%d", *f.Route)
	}
	if f.State != nil {
		push(" AND "+cols.State+" = $%d", *f.State)
	}
	for _, pred := range extra {
		push(" AND "+pred.Column+" = $%d", pred.Value)
	}
	if q.Cursor != nil {
		args = append(args, q.Cursor.At, q.Cursor.ID)
		fmt.Fprintf(b, " AND (%s, %s) < ($%d, $%d)", cols.CreatedAt, cols.ID, len(args)-1, len(args))
	}
	args = append(args, q.Limit+1)
	fmt.Fprintf(b, " ORDER BY %s DESC, %s DESC LIMIT $%d", cols.CreatedAt, cols.ID, len(args))
	return args
}

// QueryPage executes a paginated list query (which must select up to limit+1 rows),
// scans each row with scan, and slices to limit with a formatted TimeUUID cursor if more rows exist.
func QueryPage[T any](
	ctx context.Context,
	db Querier,
	sqlQuery string,
	args []any,
	limit int,
	scan func(pgx.Row) (T, error),
	cursor func(T) (time.Time, uuid.UUID),
) ([]T, *string, error) {
	rows, err := db.Query(ctx, sqlQuery, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	records := make([]T, 0, limit)
	for rows.Next() {
		record, err := scan(rows)
		if err != nil {
			return nil, nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(records) <= limit {
		return records, nil, nil
	}
	last := records[limit-1]
	at, id := cursor(last)
	next := httpkit.FormatTimeUUIDCursor(at, id.String())
	return records[:limit], &next, nil
}
