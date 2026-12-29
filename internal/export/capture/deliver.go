package capture

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/audit"
)

const (
	sendTimeout   = 5 * time.Second
	drainDeadline = 10 * time.Second
)

var errUnroutable = errors.New("capture policy no longer routes to a capture sink")

type route struct {
	sinkID                   string
	sinkType                 destination.Type
	format                   destination.Format
	url                      string
	settings                 json.RawMessage
	credentialID             *string
	localRetentionEnabled    bool
	localRetentionTTLSeconds *int
}

// Workers share the bounded queue. No locks are held across database or
// destination I/O. All outstanding deliveries share one shutdown deadline.
func (m *Manager) deliverLoop(ctx context.Context, workers int, deliver func(context.Context, queued)) {
	deliveryCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for item := range m.queue {
				if deliveryCtx.Err() != nil {
					m.drop(dropStale)
					continue
				}
				if ctx.Err() != nil {
					drainCtx, stop := context.WithTimeout(deliveryCtx, sendTimeout)
					deliver(drainCtx, item)
					stop()
					continue
				}
				deliver(deliveryCtx, item)
			}
		})
	}
	<-ctx.Done()
	timer := time.AfterFunc(drainDeadline, cancel)
	defer timer.Stop()
	// A collector finishing late must never send to the closed queue.
	m.budget.mu.Lock()
	m.stopped = true
	close(m.queue)
	m.budget.mu.Unlock()
	wg.Wait()
}

func (m *Manager) deliver(ctx context.Context, item queued) {
	r, credential, err := m.route(ctx, item)
	if errors.Is(err, errUnroutable) {
		m.audit(ctx, item, "capture.dropped", "success")
		m.drop(dropStale)
		return
	}
	if err != nil {
		m.failed.Add(1)
		m.log.Warn("capture delivery failed", "request_id", item.requestID, "code", "database")
		return
	}
	if r.localRetentionEnabled && r.localRetentionTTLSeconds != nil && item.local != nil {
		if err := m.storeLocal(ctx, item, *r.localRetentionTTLSeconds); err != nil {
			m.log.Warn("local capture payload retention failed", "request_id", item.requestID, "code", "database")
		}
	}
	if err := m.send(ctx, r, credential, item); err != nil {
		m.audit(ctx, item, "capture.failed", "failure")
		m.failed.Add(1)
		m.log.Warn("capture delivery failed", "request_id", item.requestID, "code", destination.DeliveryErrorCode(err))
		return
	}
	m.audit(ctx, item, "capture.delivered", "success")
	m.delivered.Add(1)
}

func (m *Manager) route(ctx context.Context, item queued) (route, []byte, error) {
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return route{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var r route
	err = tx.QueryRow(ctx, routeSinkSQL, item.policyID, item.etag).Scan(
		&r.sinkID, &r.sinkType, &r.format, &r.url, &r.settings, &r.credentialID,
		&r.localRetentionEnabled, &r.localRetentionTTLSeconds,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return route{}, nil, errUnroutable
	}
	if err != nil {
		return route{}, nil, err
	}
	credential, err := destination.ReadCredential(ctx, tx, m.keys, m.installation, r.credentialID)
	if err != nil {
		return route{}, nil, err
	}
	return r, credential, tx.Commit(ctx)
}

func (m *Manager) send(ctx context.Context, r route, credential []byte, item queued) error {
	spec, err := destination.ParseSpec(r.sinkType, r.format, r.settings)
	if err != nil {
		return err
	}
	target, err := destination.Load(r.sinkID, r.url, spec, credential)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	return m.sender.Send(ctx, target, destination.Record{
		ID: item.requestID, Stream: "captures", At: item.at, Data: item.record, ObjectKey: objectKey(item.requestID),
	})
}

func (m *Manager) storeLocal(ctx context.Context, item queued, ttlSeconds int) error {
	if item.local == nil || ttlSeconds < MinLocalRetentionTTLSeconds {
		return nil
	}
	var inputJSON []byte
	if len(item.local.Input) > 0 {
		encoded, err := json.Marshal(item.local.Input)
		if err != nil {
			return err
		}
		inputJSON = encoded
	}
	var toolCallsJSON []byte
	if len(item.local.ToolCalls) > 0 {
		encoded, err := json.Marshal(item.local.ToolCalls)
		if err != nil {
			return err
		}
		toolCallsJSON = encoded
	}
	capturedAt := item.at.UTC()
	expiresAt := capturedAt.Add(time.Duration(ttlSeconds) * time.Second)
	_, err := m.pool.Exec(ctx, upsertLocalPayloadSQL,
		item.requestID, item.policyID, inputJSON, item.local.Output, toolCallsJSON,
		item.local.ByteSize, capturedAt, expiresAt,
	)
	return err
}

func (m *Manager) audit(ctx context.Context, item queued, action, outcome string) {
	var project *string
	if item.projectID != "" {
		project = &item.projectID
	}
	if err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		return audit.Insert(ctx, tx, audit.Entry{
			Action: action, ResourceType: "payload_capture", ResourceID: item.requestID, Outcome: outcome, UserAgentFamily: "other", ProjectID: project,
		})
	}); err != nil {
		m.log.Warn("capture audit failed", "request_id", item.requestID, "code", "database")
	}
}
