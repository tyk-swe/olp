package admin

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

func writeJSONL(w http.ResponseWriter, r *http.Request, name string, data []byte) error {
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	return httpwire.Compress(data, httpwire.ResponseCoding(r)).Write(w, r, http.StatusOK)
}

func (s *API) exportRequestsJSONL(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	format, err := reports.ParseJSONLFormat(r.URL.Query().Get("format"))
	if err != nil {
		return err
	}
	filters, err := s.requestFilters(r, p)
	if err != nil {
		return err
	}
	tx, err := s.Access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	items, err := reports.ReadRequestJSONLExport(r.Context(), tx, filters)
	if rollbackErr := tx.Rollback(r.Context()); rollbackErr != nil && err == nil {
		err = rollbackErr
	}
	if err != nil {
		return err
	}
	data, err := reports.RequestJSONL(items, format)
	if err != nil {
		return err
	}
	return writeJSONL(w, r, "olp-requests.jsonl", data)
}
