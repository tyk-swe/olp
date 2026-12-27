package audit

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"iter"
	"net/http"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

const (
	exportMaxRows  = 10000
	exportMaxBytes = 32 << 20
)

type boundedBuffer struct {
	bytes.Buffer
	kind string
}

func (b *boundedBuffer) Write(data []byte) (int, error) {
	if len(data) > exportMaxBytes-b.Len() {
		return 0, problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the filters to produce a "+b.kind+" export of at most 32 MiB.")
	}
	return b.Buffer.Write(data)
}

func (a *API) exportCSV(w http.ResponseWriter, r *http.Request, _ authz.Principal) error {
	filters, err := parseAuditFilters(r)
	if err != nil {
		return err
	}
	data, err := a.readExport(r.Context(), filters, encodeAuditCSV)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="olp-audit.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	return httpwire.Compress(data, httpwire.ResponseCoding(r)).Write(w, r, http.StatusOK)
}

func (a *API) exportJSONL(w http.ResponseWriter, r *http.Request, _ authz.Principal) error {
	filters, err := parseAuditFilters(r)
	if err != nil {
		return err
	}
	data, err := a.readExport(r.Context(), filters, encodeAuditJSONL)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="olp-audit.jsonl"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	return httpwire.Compress(data, httpwire.ResponseCoding(r)).Write(w, r, http.StatusOK)
}

type auditEncoder func(iter.Seq2[int, auditListItem]) ([]byte, error)

func (a *API) readExport(ctx context.Context, filters auditFilters, encode auditEncoder) ([]byte, error) {
	tx, err := a.server.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	data, err := readAuditExportRows(ctx, tx, filters, encode)
	if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && err == nil {
		err = rollbackErr
	}
	return data, err
}

func readAuditExportRows(ctx context.Context, q database.Queryer, filters auditFilters, encode auditEncoder) ([]byte, error) {
	rows, err := q.Query(ctx, auditSelectColumns+`
        WHERE `+auditFilterPredicates+`
        ORDER BY a.id DESC LIMIT 10001`, filters.args()...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// Encode each row as it arrives. Only the capped response needs to stay
	// in memory so an oversized export can still return 422 before headers.
	var scanErr error
	data, err := encode(func(yield func(int, auditListItem) bool) {
		for i := 0; rows.Next(); i++ {
			var item auditListItem
			item, scanErr = pgx.RowToStructByPos[auditListItem](rows)
			if scanErr != nil || !yield(i, item) {
				return
			}
		}
	})
	if scanErr != nil {
		return nil, scanErr
	}
	if err != nil {
		return nil, err
	}
	return data, rows.Err()
}

func csvCell(value string) string {
	start := strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\uFEFF' })
	if start != "" && strings.ContainsRune("=+-@", rune(start[0])) ||
		strings.HasPrefix(value, "\t") || strings.HasPrefix(value, "\r") || strings.HasPrefix(value, "\n") {
		return "'" + value
	}
	return value
}

func optionalString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func optionalJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	return string(trimmed)
}

func encodeAuditCSV(items iter.Seq2[int, auditListItem]) ([]byte, error) {
	buffer := boundedBuffer{kind: "CSV"}
	writer := csv.NewWriter(&buffer)
	writer.UseCRLF = true
	if err := writer.Write([]string{
		"id",
		"occurred_at",
		"actor_type",
		"actor_user_id",
		"actor_management_token_id",
		"actor_email",
		"actor_label",
		"action",
		"resource_type",
		"resource_id",
		"outcome",
		"source_ip",
		"user_agent_family",
		"before_value",
		"after_value",
	}); err != nil {
		return nil, err
	}
	for i, item := range items {
		if i >= exportMaxRows {
			return nil, problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the audit filters to at most 10000 events.")
		}
		row := []string{
			item.ID,
			item.OccurredAt,
			item.ActorType,
			optionalString(item.ActorUserID),
			optionalString(item.ActorManagementTokenID),
			optionalString(item.ActorEmail),
			optionalString(item.ActorLabel),
			item.Action,
			item.ResourceType,
			optionalString(item.ResourceID),
			item.Outcome,
			optionalString(item.SourceIP),
			optionalString(item.UserAgentFamily),
			optionalJSON(item.BeforeValue),
			optionalJSON(item.AfterValue),
		}
		for i, value := range row {
			row[i] = csvCell(value)
		}
		if err := writer.Write(row); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	return buffer.Bytes(), writer.Error()
}

func encodeAuditJSONL(items iter.Seq2[int, auditListItem]) ([]byte, error) {
	buffer := boundedBuffer{kind: "JSONL"}
	for i, item := range items {
		if i >= exportMaxRows {
			return nil, problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the audit filters to at most 10000 events.")
		}
		line, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		if _, err := buffer.Write(line); err != nil {
			return nil, err
		}
		if _, err := buffer.Write([]byte{'\n'}); err != nil {
			return nil, err
		}
	}
	return buffer.Bytes(), nil
}
