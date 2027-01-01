package exports

import (
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

const (
	workerInterval   = 2 * time.Second
	workerPassBudget = 5 * time.Minute
	defaultBatchSize = 500
)

// Worker executes queued asynchronous request export jobs in keyset-paginated
// batches and streams gzip-compressed output into ArtifactStore.
type Worker struct {
	Pool        *pgxpool.Pool
	Store       *Store
	Artifacts   ArtifactStore
	BatchSize   int
	ArtifactTTL time.Duration
	Log         *slog.Logger
	Now         func() time.Time
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func (w *Worker) batchSize() int {
	if w.BatchSize > 0 {
		return w.BatchSize
	}
	return defaultBatchSize
}

func (w *Worker) ttl() time.Duration {
	if w.ArtifactTTL > 0 {
		return w.ArtifactTTL
	}
	return DefaultArtifactTTL
}

// Run executes the export worker loop under worker.TaskRequestExport.
func (w *Worker) Run(ctx context.Context) {
	worker.Run(ctx, worker.Loop{
		Task:               worker.TaskRequestExport,
		Interval:           workerInterval,
		Budget:             workerPassBudget,
		Health:             w.Pool,
		Log:                w.Log,
		Pass:               w.Pass,
		ContinueOnProgress: true,
	})
}

// Pass claims and processes at most one queued export job.
func (w *Worker) Pass(ctx context.Context) (bool, error) {
	job, claimed, err := w.Store.ClaimNext(ctx)
	if err != nil {
		return false, err
	}
	if !claimed {
		return false, nil
	}
	w.executeJob(ctx, job)
	return true, nil
}

// ExpireArtifacts deletes stored artifacts for expired completed jobs and marks
// them expired. Designed to run during periodic maintenance passes.
func (w *Worker) ExpireArtifacts(ctx context.Context, now time.Time) (int64, error) {
	expired, err := w.Store.ListExpired(ctx, now, 200)
	if err != nil {
		return 0, err
	}
	var count int64
	for _, item := range expired {
		if item.ArtifactRef != nil && *item.ArtifactRef != "" && w.Artifacts != nil {
			if err := w.Artifacts.Delete(ctx, *item.ArtifactRef); err != nil && w.Log != nil {
				w.Log.Warn("failed to delete expired export artifact", "job_id", item.ID, "error", err)
			}
		}
		if err := w.Store.MarkExpired(ctx, item.ID); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

type runtimeAuthz struct {
	scope           reports.ProjectScope
	canReadPayloads bool
}

// resolveRuntimeAuthz re-verifies the job creator's current role, payload
// permission, and project visibility at worker execution time so revoked or
// downgraded principals cannot export restricted data.
func (w *Worker) resolveRuntimeAuthz(ctx context.Context, job Job) (runtimeAuthz, error) {
	scope := reports.OnlyProjects(job.ProjectIDs...)
	if job.AllProjects {
		scope = reports.AllProjects()
	}
	canReadPayloads := job.CanReadPayloads

	if job.CreatedByUserID != nil && *job.CreatedByUserID != "" {
		var role string
		var allProjects, active bool
		err := w.Pool.QueryRow(
			ctx,
			`SELECT role, access_scope = 'global', active FROM olp.users WHERE id = $1::uuid`,
			*job.CreatedByUserID,
		).Scan(&role, &allProjects, &active)
		if errors.Is(err, pgx.ErrNoRows) || !active {
			return runtimeAuthz{}, problem.Forbidden()
		}
		if err != nil {
			return runtimeAuthz{}, err
		}
		p := authz.Principal{
			User:        authz.User{ID: *job.CreatedByUserID, Role: role},
			Kind:        "user",
			AllProjects: allProjects,
		}
		if p.Authorize(authz.Usage) != nil {
			return runtimeAuthz{}, problem.Forbidden()
		}
		canReadPayloads = canReadPayloads && (p.Authorize(authz.ReadPayloads) == nil)
		if !allProjects {
			rows, err := w.Pool.Query(ctx, `SELECT project_id::text FROM olp.effective_project_members WHERE user_id = $1::uuid`, *job.CreatedByUserID)
			if err != nil {
				return runtimeAuthz{}, err
			}
			defer rows.Close()
			currentProjects := map[string]struct{}{}
			for rows.Next() {
				var pid string
				if err := rows.Scan(&pid); err != nil {
					return runtimeAuthz{}, err
				}
				currentProjects[pid] = struct{}{}
			}
			if err := rows.Err(); err != nil {
				return runtimeAuthz{}, err
			}
			var intersected []string
			if job.AllProjects {
				for pid := range currentProjects {
					intersected = append(intersected, pid)
				}
			} else {
				for _, pid := range job.ProjectIDs {
					if _, ok := currentProjects[pid]; ok {
						intersected = append(intersected, pid)
					}
				}
			}
			scope = reports.OnlyProjects(intersected...)
		}
	}

	if job.Filters.ProjectID != nil && !job.AllProjects {
		if !slices.Contains(job.ProjectIDs, *job.Filters.ProjectID) {
			return runtimeAuthz{}, problem.Forbidden()
		}
	}
	return runtimeAuthz{scope: scope, canReadPayloads: canReadPayloads}, nil
}

func (w *Worker) executeJob(ctx context.Context, job Job) {
	fail := func(rowCount int64, err error) {
		code := "export_failed"
		msg := "The export job failed."
		if p, ok := errors.AsType[*problem.Problem](err); ok {
			code = p.Code
			msg = p.Detail
		} else if err != nil {
			msg = err.Error()
		}
		if markErr := w.Store.MarkFailed(context.WithoutCancel(ctx), job.ID, rowCount, code, msg); markErr != nil && w.Log != nil {
			w.Log.Warn("failed to mark export job failed", "job_id", job.ID, "error", markErr)
		}
	}

	rtAuthz, err := w.resolveRuntimeAuthz(ctx, job)
	if err != nil {
		fail(0, err)
		return
	}

	denied, err := reports.LoadDeniedFields(ctx, w.Pool)
	if err != nil {
		fail(0, err)
		return
	}

	jsonlFormat := reports.JSONLFormatEvalRecord
	if job.JSONLFormat != nil {
		jsonlFormat = *job.JSONLFormat
	}
	effectiveFields, err := reports.ResolveExportFields(job.Format, jsonlFormat, job.RequestedFields, denied, rtAuthz.canReadPayloads)
	if err != nil {
		fail(0, err)
		return
	}

	filters, err := job.Filters.ToRequestFilters(rtAuthz.scope)
	if err != nil {
		fail(0, err)
		return
	}
	if filters.Search != nil && !rtAuthz.canReadPayloads {
		fail(0, problem.Forbidden())
		return
	}

	tmpFile, err := os.CreateTemp("", "olp-export-*.gz")
	if err != nil {
		fail(0, err)
		return
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}
	defer cleanupTmp()

	gz := gzip.NewWriter(tmpFile)
	rowCount, cancelled, err := w.streamExport(ctx, job, filters, jsonlFormat, effectiveFields, rtAuthz.canReadPayloads, gz)
	if err != nil {
		_ = gz.Close()
		fail(rowCount, err)
		return
	}
	if cancelled {
		_ = gz.Close()
		if markErr := w.Store.MarkCancelled(context.WithoutCancel(ctx), job.ID, rowCount); markErr != nil && w.Log != nil {
			w.Log.Warn("failed to mark export job cancelled", "job_id", job.ID, "error", markErr)
		}
		return
	}
	if err := gz.Close(); err != nil {
		fail(rowCount, err)
		return
	}
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		fail(rowCount, err)
		return
	}

	filename := fmt.Sprintf("olp-requests-%s.%s.gz", job.ID, job.Format)
	artifact, err := w.Artifacts.Put(ctx, filename, "application/gzip", tmpFile)
	if err != nil {
		fail(rowCount, err)
		return
	}

	// Re-check cancellation right before publishing the artifact so a late
	// cancel never leaves an orphaned artifact behind.
	if cancelNow, checkErr := w.Store.IsCancelRequested(ctx, job.ID); checkErr == nil && cancelNow {
		_ = w.Artifacts.Delete(context.WithoutCancel(ctx), artifact.Ref)
		_ = w.Store.MarkCancelled(context.WithoutCancel(ctx), job.ID, rowCount)
		return
	}

	expiresAt := w.now().Add(w.ttl())
	if err := w.Store.MarkCompleted(ctx, job.ID, rowCount, effectiveFields, artifact, expiresAt); err != nil {
		_ = w.Artifacts.Delete(context.WithoutCancel(ctx), artifact.Ref)
		fail(rowCount, err)
		return
	}
}

func (w *Worker) streamExport(
	ctx context.Context,
	job Job,
	filters reports.RequestFilters,
	jsonlFormat reports.JSONLFormat,
	effectiveFields []string,
	canReadPayloads bool,
	dst io.Writer,
) (int64, bool, error) {
	maxRows := int64(job.MaxRows)
	if maxRows <= 0 || maxRows > MaxExportRows {
		maxRows = MaxExportRows
	}
	batchSize := w.batchSize()
	var totalRows int64
	var cursor *usage.Cursor

	var csvWriter *csv.Writer
	includeContainerSessions := slices.Contains(effectiveFields, "container_sessions")
	if job.Format == reports.ExportFormatCSV {
		csvWriter = csv.NewWriter(dst)
		csvWriter.UseCRLF = true
		if err := reports.WriteRequestCSVHeader(csvWriter, effectiveFields); err != nil {
			return 0, false, err
		}
	}

	actor := jobActor(job)

	for totalRows < maxRows {
		if ctx.Err() != nil {
			return totalRows, false, ctx.Err()
		}
		cancelled, err := w.Store.IsCancelRequested(ctx, job.ID)
		if err != nil {
			return totalRows, false, err
		}
		if cancelled {
			return totalRows, true, nil
		}

		remaining := int(min(int64(batchSize), maxRows-totalRows))
		if job.Format == reports.ExportFormatCSV {
			rows, next, err := reports.ReadRequestExportBatch(ctx, w.Pool, filters, cursor, remaining, includeContainerSessions)
			if err != nil {
				return totalRows, false, err
			}
			for _, row := range rows {
				if err := reports.WriteRequestCSVRow(csvWriter, row, effectiveFields); err != nil {
					return totalRows, false, err
				}
			}
			csvWriter.Flush()
			if err := csvWriter.Error(); err != nil {
				return totalRows, false, err
			}
			totalRows += int64(len(rows))
			cursor = next
		} else {
			rows, payloadReads, next, err := reports.ReadRequestJSONLExportBatch(
				ctx, w.Pool, filters, jsonlFormat, canReadPayloads, effectiveFields, cursor, remaining,
			)
			if err != nil {
				return totalRows, false, err
			}
			for _, row := range rows {
				if err := reports.WriteRequestJSONLRow(dst, row, jsonlFormat, effectiveFields); err != nil {
					return totalRows, false, err
				}
			}
			if len(payloadReads) > 0 {
				if err := w.auditPayloadReads(ctx, actor, payloadReads); err != nil {
					return totalRows, false, err
				}
			}
			totalRows += int64(len(rows))
			cursor = next
		}

		if err := w.Store.UpdateProgress(ctx, job.ID, totalRows, effectiveFields); err != nil {
			return totalRows, false, err
		}
		if cursor == nil {
			break
		}
	}

	return totalRows, false, nil
}

func jobActor(job Job) authz.Actor {
	if job.CreatedByUserID != nil && *job.CreatedByUserID != "" {
		return authz.UserActor(*job.CreatedByUserID)
	}
	return authz.System
}

func (w *Worker) auditPayloadReads(ctx context.Context, actor authz.Actor, reads []reports.JSONLExportPayloadRef) error {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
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
	if err := access.AuditBatch(ctx, tx, nil, actor, items); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
