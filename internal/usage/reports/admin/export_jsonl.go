package admin

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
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

func includeJSONLPayloads(p authz.Principal) bool {
	return p.Authorize(authz.ReadPayloads) == nil
}

func payloadReadAuditItems(reads []reports.JSONLExportPayloadRef) []access.AuditItem {
	if len(reads) == 0 {
		return nil
	}
	items := make([]access.AuditItem, len(reads))
	for i, read := range reads {
		items[i] = access.AuditItem{
			Action:    "request.payload.read",
			Resource:  "request",
			ID:        read.RequestID,
			Outcome:   "success",
			ProjectID: read.ProjectID,
		}
	}
	return items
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
	requestedFields := reports.ParseFieldsQuery(r.URL.Query()["fields"])
	includePayloads := includeJSONLPayloads(p)
	txOpts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	if includePayloads {
		txOpts.AccessMode = pgx.ReadWrite
	}
	ctx := r.Context()
	tx, err := s.Access.Pool.BeginTx(ctx, txOpts)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	denied, err := reports.LoadDeniedFields(ctx, tx)
	if err != nil {
		return err
	}
	effectiveFields, err := reports.ResolveExportFields(reports.ExportFormatJSONL, format, requestedFields, denied, includePayloads)
	if err != nil {
		return err
	}

	exported, err := reports.ReadRequestJSONLExportWithFields(ctx, tx, filters, format, includePayloads, effectiveFields)
	if err != nil {
		return err
	}
	if audits := payloadReadAuditItems(exported.PayloadReads); len(audits) > 0 {
		if err = access.AuditBatch(ctx, tx, r, p.Actor(), audits); err != nil {
			return err
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
	} else if err = tx.Rollback(ctx); err != nil {
		return err
	}
	return writeJSONL(w, r, "olp-requests.jsonl", exported.Data)
}
