package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

func writeAttachment(w http.ResponseWriter, r *http.Request, contentType, name string, data []byte) error {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	return httpwire.Compress(data, httpwire.ResponseCoding(r)).Write(w, r, http.StatusOK)
}

func (s *API) exportRequestsCSV(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	filters, err := s.requestFilters(r, p)
	if err != nil {
		return err
	}
	requestedFields := reports.ParseFieldsQuery(r.URL.Query()["fields"])
	tx, err := s.Access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	denied, err := reports.LoadDeniedFields(r.Context(), tx)
	if err != nil {
		_ = tx.Rollback(r.Context())
		return err
	}
	effectiveFields, err := reports.ResolveExportFields(reports.ExportFormatCSV, "", requestedFields, denied, includeJSONLPayloads(p))
	if err != nil {
		_ = tx.Rollback(r.Context())
		return err
	}
	items, err := reports.ReadRequestExport(r.Context(), tx, filters)
	if rollbackErr := tx.Rollback(r.Context()); rollbackErr != nil && err == nil {
		err = rollbackErr
	}
	if err != nil {
		return err
	}
	data, err := reports.RequestCSVWithFields(items, effectiveFields)
	if err != nil {
		return err
	}
	return writeAttachment(w, r, "text/csv; charset=utf-8", "olp-requests.csv", data)
}

func (s *API) exportUsageCSV(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	filters, err := usageFilters(r, p)
	if err != nil {
		return err
	}
	dimension, err := reports.ParseDimension(strings.TrimSpace(r.URL.Query().Get("dimension")), filters)
	if err != nil {
		return err
	}
	tx, err := s.Access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	summary, err := reports.ReadSummary(r.Context(), tx, filters, time.Now())
	if err != nil {
		_ = tx.Rollback(r.Context())
		return err
	}
	breakdown, err := reports.ReadBreakdownExport(r.Context(), tx, filters, dimension)
	if rollbackErr := tx.Rollback(r.Context()); rollbackErr != nil && err == nil {
		err = rollbackErr
	}
	if err != nil {
		return err
	}
	data, err := reports.UsageCSV(filters, dimension, summary, breakdown)
	if err != nil {
		return err
	}
	return writeAttachment(w, r, "text/csv; charset=utf-8", "olp-usage.csv", data)
}
