//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/export/stream"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/tests/harness"
)

type exportSQLTracer struct {
	mu      sync.Mutex
	queries []string
}

func (tr *exportSQLTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.mu.Lock()
	tr.queries = append(tr.queries, data.SQL)
	tr.mu.Unlock()
	return ctx
}

func (tr *exportSQLTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *exportSQLTracer) countContaining(sub string) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	n := 0
	for _, q := range tr.queries {
		if strings.Contains(q, sub) {
			n++
		}
	}
	return n
}

func (tr *exportSQLTracer) firstIndexContaining(sub string) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for i, q := range tr.queries {
		if strings.Contains(q, sub) {
			return i
		}
	}
	return -1
}

func newExportTracedPool(t *testing.T, base *pgxpool.Pool) (*pgxpool.Pool, *exportSQLTracer) {
	t.Helper()
	tracer := &exportSQLTracer{}
	cfg := base.Config().Copy()
	cfg.ConnConfig.Tracer = tracer
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p, tracer
}

func localTestPolicy() *egress.Policy {
	return &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
}

func TestExportStreamWorkerPreventsHeadOfLineBlockingAndPreservesOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	keys, installation := notificationKeys(t, pool)
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		t.Fatal(err)
	}

	const (
		healthySinks   = 3
		recordsPerSink = 6
	)

	unblockSlow := make(chan struct{})
	slowStarted := make(chan struct{})
	var slowStartOnce sync.Once
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowStartOnce.Do(func() { close(slowStarted) })
		select {
		case <-r.Context().Done():
		case <-unblockSlow:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer slowSrv.Close()
	defer close(unblockSlow)

	var (
		mu             sync.Mutex
		seenBySink     = make(map[string][]string)
		healthyDeliver atomic.Int64
	)
	allHealthyDone := make(chan struct{})
	var healthyCloseOnce sync.Once
	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkKey := r.URL.Query().Get("sink")
		eventID := r.Header.Get("X-OLP-Event-ID")
		mu.Lock()
		seenBySink[sinkKey] = append(seenBySink[sinkKey], eventID)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		if healthyDeliver.Add(1) == healthySinks*recordsPerSink {
			healthyCloseOnce.Do(func() { close(allHealthyDone) })
		}
	}))
	defer healthySrv.Close()

	// Give the hanging sink the lexicographically smallest UUID so it sorts first
	// in activePairsSQL (ORDER BY s.id).
	slowSinkID := "00000000-0000-4000-8000-000000000001"
	mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,enabled,etag,created_by)
 VALUES($1,'hanging-sink','https',$2,ARRAY['audit'],'json','{}',true,$1,$3)`, slowSinkID, slowSrv.URL, f.ownerID)

	healthyIDs := make([]string, healthySinks)
	for i := range healthySinks {
		healthyIDs[i] = uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,enabled,etag,created_by)
 VALUES($1,$2,'https',$3,ARRAY['audit'],'json','{}',true,$1,$4)`,
			healthyIDs[i], fmt.Sprintf("healthy-%d", i), healthySrv.URL+"?sink="+healthyIDs[i], f.ownerID)
	}

	base := time.Now().UTC().Add(-time.Minute)
	wantOrder := make([]string, recordsPerSink)
	for i := range recordsPerSink {
		recID := uuid.NewString()
		wantOrder[i] = recID
		queued := base.Add(time.Duration(i) * time.Second)
		mustExec(t, pool, `INSERT INTO olp.export_records(id,stream,source_id,route,outcome,occurred_at,queued_at,payload)
 VALUES($1,'audit',$1,'','ok',$2,$2,'{"seq":1}')`, recID, queued)
		mustExec(t, pool, `INSERT INTO olp.export_pending(sink_id,record_id,next_attempt_at) VALUES($1,$2,$3)`, slowSinkID, recID, base)
		for _, sid := range healthyIDs {
			mustExec(t, pool, `INSERT INTO olp.export_pending(sink_id,record_id,next_attempt_at) VALUES($1,$2,$3)`, sid, recID, base)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w := &stream.Worker{
		Pool:         pool,
		Keys:         keys,
		Installation: installation,
		Sender:       destination.NewSender(localTestPolicy(), func(string) string { return "" }, installation),
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	go func() {
		defer close(done)
		w.Run(runCtx)
	}()

	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("hanging sink never received a request")
	}

	// Healthy sinks must finish while the hanging sink is still blocked (well under 15s DeliveryTimeout).
	select {
	case <-allHealthyDone:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatalf("healthy sinks were blocked by hanging sink (delivered %d/%d)", healthyDeliver.Load(), healthySinks*recordsPerSink)
	}

	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	for _, sid := range healthyIDs {
		got := seenBySink[sid]
		if !slices.Equal(got, wantOrder) {
			t.Errorf("sink %s delivered order = %v, want strict (queued_at,id) order %v", sid, got, wantOrder)
		}
	}
}

func TestExportStreamWorkerBatchClaimAndSettlementSQLCounts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	keys, installation := notificationKeys(t, pool)
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `UPDATE olp.installation SET active_key_version=$1 WHERE singleton`, keys.Active)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credID := uuid.NewString()
	if err := keys.Store(ctx, tx, installation, credID, secrets.SinkCredential, []byte(`{"signing_secret":"0123456789abcdef"}`), nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	const batchCount = 25
	var signed atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-OLP-Signature") != "" {
			signed.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	sinkID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,credential_id,streams,format,settings,enabled,etag,created_by)
 VALUES($1,'batch-sql-count','https',$2,$3,ARRAY['audit'],'json','{}',true,$1,$4)`, sinkID, srv.URL, credID, f.ownerID)

	base := time.Now().UTC().Add(-time.Minute)
	for i := range batchCount {
		recID := uuid.NewString()
		queued := base.Add(time.Duration(i) * time.Millisecond)
		mustExec(t, pool, `INSERT INTO olp.export_records(id,stream,source_id,route,outcome,occurred_at,queued_at,payload)
 VALUES($1,'audit',$1,'','ok',$2,$2,'{"batch":true}')`, recID, queued)
		mustExec(t, pool, `INSERT INTO olp.export_pending(sink_id,record_id,next_attempt_at) VALUES($1,$2,$3)`, sinkID, recID, base)
	}

	tracedPool, tracer := newExportTracedPool(t, pool)
	var before int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT successes_total FROM olp.worker_task_health WHERE task='export_delivery'),0)`).Scan(&before); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w := &stream.Worker{
		Pool:         tracedPool,
		Keys:         keys,
		Installation: installation,
		Sender:       destination.NewSender(localTestPolicy(), func(string) string { return "" }, installation),
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	go func() {
		defer close(done)
		w.Run(runCtx)
	}()

	harness.Eventually(t, "stream worker batch pass", 10*time.Second, func() (bool, string) {
		var successes int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT successes_total FROM olp.worker_task_health WHERE task='export_delivery'),0)`).Scan(&successes); err != nil {
			t.Fatal(err)
		}
		return successes > before, fmt.Sprintf("successes=%d before=%d", successes, before)
	})
	cancel()
	<-done

	if got := signed.Load(); got != batchCount {
		t.Fatalf("signed deliveries = %d, want %d", got, batchCount)
	}
	// Note: ContinueOnProgress triggers a second empty pass after the first pass succeeds,
	// so readSinkSQL may run once for the 25-record batch and once on the follow-up empty check.
	// Credential decryption, claim update, finish update, and cursor checkpoint must each run ONCE.
	if got := tracer.countContaining("FROM olp.secrets WHERE id=$1"); got != 1 {
		t.Errorf("credential read queries = %d, want 1", got)
	}
	if got := tracer.countContaining("UPDATE olp.export_pending AS p SET attempts="); got != 1 {
		t.Errorf("batch claim UPDATE count = %d, want 1", got)
	}
	if got := tracer.countContaining("UPDATE olp.export_pending AS p SET delivered_at="); got != 1 {
		t.Errorf("batch finish UPDATE count = %d, want 1", got)
	}
	if got := tracer.countContaining("INSERT INTO olp.export_cursors"); got != 1 {
		t.Errorf("checkpoint cursor query count = %d, want 1", got)
	}

	var deliveredTotal int64
	if err := pool.QueryRow(ctx, `SELECT delivered_total FROM olp.export_cursors WHERE sink_id=$1 AND stream='audit'`, sinkID).Scan(&deliveredTotal); err != nil {
		t.Fatal(err)
	}
	if deliveredTotal != batchCount {
		t.Errorf("export_cursors.delivered_total = %d, want %d", deliveredTotal, batchCount)
	}
}

func TestManagedSinksWorkerPreventsHeadOfLineBlocking(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	keys, installation := notificationKeys(t, pool)
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		t.Fatal(err)
	}

	const (
		healthySinks   = 3
		recordsPerSink = 4
	)

	unblockSlow := make(chan struct{})
	slowStarted := make(chan struct{})
	var slowStartOnce sync.Once
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowStartOnce.Do(func() { close(slowStarted) })
		select {
		case <-r.Context().Done():
		case <-unblockSlow:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer slowSrv.Close()

	var healthyDone atomic.Int64
	allHealthyDone := make(chan struct{})
	var healthyOnce sync.Once
	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		if healthyDone.Add(1) == healthySinks*recordsPerSink {
			healthyOnce.Do(func() { close(allHealthyDone) })
		}
	}))
	defer healthySrv.Close()

	slowSinkID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.managed_export_sinks(id,name,type,destination,streams,enabled,etag,created_by)
 VALUES($1,'hanging-managed','https',$2,ARRAY['requests'],true,$1,$3)`, slowSinkID, slowSrv.URL, f.ownerID)

	now := time.Now().UTC()
	for range recordsPerSink {
		mustExec(t, pool, `INSERT INTO olp.managed_export_deliveries(id,sink_id,event_id,stream,payload,next_attempt_at,expires_at)
 VALUES($1,$2,$3,'requests','{"slow":true}',$4,$5)`,
			uuid.NewString(), slowSinkID, uuid.NewString(), now.Add(-2*time.Minute), now.Add(time.Hour))
	}

	for i := range healthySinks {
		sid := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.managed_export_sinks(id,name,type,destination,streams,enabled,etag,created_by)
 VALUES($1,$2,'https',$3,ARRAY['requests'],true,$1,$4)`, sid, fmt.Sprintf("healthy-managed-%d", i), healthySrv.URL, f.ownerID)
		for range recordsPerSink {
			mustExec(t, pool, `INSERT INTO olp.managed_export_deliveries(id,sink_id,event_id,stream,payload,next_attempt_at,expires_at)
 VALUES($1,$2,$3,'requests','{"ok":true}',$4,$5)`,
				uuid.NewString(), sid, uuid.NewString(), now.Add(-time.Minute), now.Add(time.Hour))
		}
	}

	w := &sinks.Worker{
		Pool:         pool,
		Keys:         keys,
		Installation: installation,
		Egress:       localTestPolicy(),
	}

	deliverErr := make(chan error, 1)
	go func() {
		_, err := w.Deliver(ctx)
		deliverErr <- err
	}()

	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		close(unblockSlow)
		t.Fatal("hanging managed sink never received a request")
	}

	// All 12 healthy deliveries must complete while the hanging sink is still blocked.
	select {
	case <-allHealthyDone:
	case <-time.After(2 * time.Second):
		close(unblockSlow)
		t.Fatalf("healthy managed sinks blocked by hanging sink (delivered %d/%d)", healthyDone.Load(), healthySinks*recordsPerSink)
	}

	close(unblockSlow)
	if err := <-deliverErr; err != nil {
		t.Fatalf("Deliver() err = %v", err)
	}
}

func TestManagedSinksWorkerBatchSQLCountsAndLockOrdering(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	keys, installation := notificationKeys(t, pool)
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `UPDATE olp.installation SET active_key_version=$1 WHERE singleton`, keys.Active)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cred1, cred2 := uuid.NewString(), uuid.NewString()
	if err := keys.Store(ctx, tx, installation, cred1, secrets.SinkCredential, []byte("secret-managed-1"), nil); err != nil {
		t.Fatal(err)
	}
	if err := keys.Store(ctx, tx, installation, cred2, secrets.SinkCredential, []byte("secret-managed-2"), nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var signed atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-OLP-Signature") != "" && r.Header.Get("Idempotency-Key") != "" {
			signed.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	sink1, sink2 := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.managed_export_sinks(id,name,type,destination,streams,enabled,credential_id,etag,created_by)
 VALUES($1,'ms-1','https',$3,ARRAY['requests'],true,$4,$1,$6),($2,'ms-2','https',$3,ARRAY['requests'],true,$5,$2,$6)`,
		sink1, sink2, srv.URL, cred1, cred2, f.ownerID)

	now := time.Now().UTC()
	for i := range 16 {
		sid := sink1
		if i%2 == 1 {
			sid = sink2
		}
		mustExec(t, pool, `INSERT INTO olp.managed_export_deliveries(id,sink_id,event_id,stream,payload,next_attempt_at,expires_at)
 VALUES($1,$2,$3,'requests','{"n":1}',$4,$5)`,
			uuid.NewString(), sid, uuid.NewString(), now.Add(-time.Minute), now.Add(time.Hour))
	}

	tracedPool, tracer := newExportTracedPool(t, pool)
	w := &sinks.Worker{
		Pool:         tracedPool,
		Keys:         keys,
		Installation: installation,
		Egress:       localTestPolicy(),
	}
	progress, err := w.Deliver(ctx)
	if err != nil {
		t.Fatalf("Deliver() err = %v", err)
	}
	if !progress {
		t.Fatal("expected progress=true")
	}
	if got := signed.Load(); got != 16 {
		t.Fatalf("signed deliveries = %d, want 16", got)
	}

	if got := tracer.countContaining("FOR UPDATE OF d SKIP LOCKED"); got != 1 {
		t.Errorf("batch claim SELECT count = %d, want 1", got)
	}
	if got := tracer.countContaining("SET lease=v.lease,attempts=d.attempts+1"); got != 1 {
		t.Errorf("batch lease UPDATE count = %d, want 1", got)
	}
	if got := tracer.countContaining("FROM olp.secrets WHERE id=ANY"); got != 1 {
		t.Errorf("KeyRing.ReadBatch query count = %d, want 1", got)
	}
	if got := tracer.countContaining("FROM olp.secrets WHERE id=$1"); got != 0 {
		t.Errorf("per-record secret read count = %d, want 0", got)
	}

	if got := tracer.countContaining("begin"); got != 3 {
		t.Errorf("total transactions (expire + claim + settle) = %d, want 3", got)
	}
	parentLockIdx := tracer.firstIndexContaining("SELECT id FROM olp.managed_export_sinks WHERE id=ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE")
	settleUpdateIdx := tracer.firstIndexContaining("SET status=v.status,lease=NULL")
	sinkCounterIdx := tracer.firstIndexContaining("UPDATE olp.managed_export_sinks AS s")
	if parentLockIdx < 0 || settleUpdateIdx < 0 || sinkCounterIdx < 0 {
		t.Fatalf("missing expected settlement queries: parentLockIdx=%d settleUpdateIdx=%d sinkCounterIdx=%d",
			parentLockIdx, settleUpdateIdx, sinkCounterIdx)
	}
	if !(parentLockIdx < settleUpdateIdx && settleUpdateIdx < sinkCounterIdx) {
		t.Errorf("lock ordering violated: parentLockIdx=%d settleUpdateIdx=%d sinkCounterIdx=%d",
			parentLockIdx, settleUpdateIdx, sinkCounterIdx)
	}

	var totalDelivered int64
	if err := pool.QueryRow(ctx, `SELECT sum(delivered_total) FROM olp.managed_export_sinks WHERE id IN ($1,$2)`, sink1, sink2).Scan(&totalDelivered); err != nil {
		t.Fatal(err)
	}
	if totalDelivered != 16 {
		t.Errorf("total delivered_total = %d, want 16", totalDelivered)
	}
}

func TestManagedSinksWorkerFloodedFailingSinkDoesNotStarveHealthySinks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	keys, installation := notificationKeys(t, pool)
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		t.Fatal(err)
	}

	failingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failingSrv.Close()

	var healthyReceived atomic.Int64
	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env map[string]any
		if err := json.NewDecoder(r.Body).Decode(&env); err == nil {
			healthyReceived.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer healthySrv.Close()

	failingSink := uuid.NewString()
	healthySink1 := uuid.NewString()
	healthySink2 := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.managed_export_sinks(id,name,type,destination,streams,enabled,etag,created_by)
 VALUES($1,'flooded-fail','https',$4,ARRAY['requests'],true,$1,$6),
       ($2,'healthy-a','https',$5,ARRAY['requests'],true,$2,$6),
       ($3,'healthy-b','https',$5,ARRAY['requests'],true,$3,$6)`,
		failingSink, healthySink1, healthySink2, failingSrv.URL, healthySrv.URL, f.ownerID)

	now := time.Now().UTC()
	// Flood the failing sink with 40 older due retry rows.
	for i := range 40 {
		mustExec(t, pool, `INSERT INTO olp.managed_export_deliveries(id,sink_id,event_id,stream,payload,next_attempt_at,expires_at)
 VALUES($1,$2,$3,'requests','{"fail":true}',$4,$5)`,
			uuid.NewString(), failingSink, uuid.NewString(), now.Add(-10*time.Minute+time.Duration(i)*time.Second), now.Add(time.Hour))
	}
	// Queue 4 newer due rows on each healthy sink.
	for _, sid := range []string{healthySink1, healthySink2} {
		for i := range 4 {
			mustExec(t, pool, `INSERT INTO olp.managed_export_deliveries(id,sink_id,event_id,stream,payload,next_attempt_at,expires_at)
 VALUES($1,$2,$3,'requests','{"healthy":true}',$4,$5)`,
				uuid.NewString(), sid, uuid.NewString(), now.Add(-time.Minute+time.Duration(i)*time.Second), now.Add(time.Hour))
		}
	}

	w := &sinks.Worker{
		Pool:         pool,
		Keys:         keys,
		Installation: installation,
		Egress:       localTestPolicy(),
	}
	progress, err := w.Deliver(ctx)
	if err != nil {
		t.Fatalf("Deliver() err = %v", err)
	}
	if !progress {
		t.Fatal("expected progress=true")
	}

	if got := healthyReceived.Load(); got != 8 {
		t.Fatalf("healthy events delivered in single pass = %d, want 8 (all healthy events)", got)
	}

	var h1Delivered, h2Delivered, fFailed int64
	if err := pool.QueryRow(ctx, `SELECT delivered_total FROM olp.managed_export_sinks WHERE id=$1`, healthySink1).Scan(&h1Delivered); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT delivered_total FROM olp.managed_export_sinks WHERE id=$1`, healthySink2).Scan(&h2Delivered); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT failed_total FROM olp.managed_export_sinks WHERE id=$1`, failingSink).Scan(&fFailed); err != nil {
		t.Fatal(err)
	}
	if h1Delivered != 4 || h2Delivered != 4 {
		t.Errorf("healthy delivered_total = (%d, %d), want (4, 4)", h1Delivered, h2Delivered)
	}
	if fFailed == 0 {
		t.Errorf("failing sink failed_total = %d, want > 0", fFailed)
	}
}
