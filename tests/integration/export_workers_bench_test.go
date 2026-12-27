//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/export/stream"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/tests/harness"
)

func execTB(tb testing.TB, pool *pgxpool.Pool, sql string, args ...any) {
	tb.Helper()
	if _, err := pool.Exec(tb.Context(), sql, args...); err != nil {
		tb.Fatalf("%s: %v", sql, err)
	}
}

func benchInstallation(tb testing.TB, pool *pgxpool.Pool) (ownerID string, keys *secrets.KeyRing, installation string) {
	tb.Helper()
	ctx := tb.Context()
	ownerID = uuid.NewString()
	execTB(tb, pool, `INSERT INTO olp.users(id,email,display_name,role,etag)
 VALUES($1::uuid,$1::text || '@example.com','Bench Owner','owner',$1::uuid)`, ownerID)

	var err error
	keys, err = secrets.ParseRingWithUnwrapper(ctx, []byte(`{"active_version":1,"keys":[{"version":1,"key":"`+strings.Repeat("01", 32)+`"}]}`), nil)
	if err != nil {
		tb.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT id::text FROM olp.installation WHERE singleton`).Scan(&installation); err != nil {
		tb.Fatal(err)
	}
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		tb.Fatal(err)
	}
	execTB(tb, pool, `UPDATE olp.installation SET active_key_version=$1 WHERE singleton`, keys.Active)
	return ownerID, keys, installation
}

func BenchmarkExportStreamWorkerMultiSink(b *testing.B) {
	ctx := b.Context()
	pool, _ := harness.Database(b)
	ownerID, keys, installation := benchInstallation(b, pool)

	const (
		numSinks       = 4
		recordsPerSink = 8
		sinkLatency    = 15 * time.Millisecond
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(sinkLatency)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		b.Fatal(err)
	}
	credID := uuid.NewString()
	if err := keys.Store(ctx, tx, installation, credID, secrets.SinkCredential, []byte(`{"signing_secret":"0123456789abcdef"}`), nil); err != nil {
		b.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		b.Fatal(err)
	}

	sinkIDs := make([]string, numSinks)
	for i := range numSinks {
		sinkIDs[i] = uuid.NewString()
		execTB(b, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,credential_id,streams,format,settings,enabled,etag,created_by)
 VALUES($1,$2,'https',$3,$4,ARRAY['audit'],'json','{}',true,$1,$5)`,
			sinkIDs[i], fmt.Sprintf("bench-stream-%d", i), srv.URL, credID, ownerID)
	}

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	w := &stream.Worker{
		Pool:         pool,
		Keys:         keys,
		Installation: installation,
		Sender:       destination.NewSender(policy, func(string) string { return "" }, installation),
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		now := time.Now().UTC()
		for j := range recordsPerSink {
			recID := uuid.NewString()
			execTB(b, pool, `INSERT INTO olp.export_records(id,stream,source_id,route,outcome,occurred_at,queued_at,payload)
 VALUES($1,'audit',$1,'','ok',$2,$3,'{"event":"bench"}')`, recID, now, now.Add(time.Duration(j)*time.Millisecond))
			for _, sinkID := range sinkIDs {
				execTB(b, pool, `INSERT INTO olp.export_pending(sink_id,record_id,next_attempt_at) VALUES($1,$2,$3)`, sinkID, recID, now.Add(-time.Second))
			}
		}
		b.StartTimer()

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.Run(runCtx)
		}()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			var pending int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.export_pending WHERE delivered_at IS NULL AND rejected_at IS NULL`).Scan(&pending); err != nil {
				cancel()
				<-done
				b.Fatal(err)
			}
			if pending == 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		<-done
	}
}

func BenchmarkManagedSinksWorkerMultiSink(b *testing.B) {
	ctx := b.Context()
	pool, _ := harness.Database(b)
	ownerID, keys, installation := benchInstallation(b, pool)

	const (
		numSinks       = 4
		recordsPerSink = 4
		sinkLatency    = 15 * time.Millisecond
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(sinkLatency)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		b.Fatal(err)
	}
	credID := uuid.NewString()
	if err := keys.Store(ctx, tx, installation, credID, secrets.SinkCredential, []byte("managed-bench-secret"), nil); err != nil {
		b.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		b.Fatal(err)
	}

	sinkIDs := make([]string, numSinks)
	for i := range numSinks {
		sinkIDs[i] = uuid.NewString()
		execTB(b, pool, `INSERT INTO olp.managed_export_sinks(id,name,type,destination,streams,enabled,credential_id,etag,created_by)
 VALUES($1,$2,'https',$3,ARRAY['requests'],true,$4,$1,$5)`,
			sinkIDs[i], fmt.Sprintf("bench-managed-%d", i), srv.URL, credID, ownerID)
	}

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	w := &sinks.Worker{
		Pool:         pool,
		Keys:         keys,
		Installation: installation,
		Egress:       policy,
	}

	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		now := time.Now().UTC()
		for _, sinkID := range sinkIDs {
			for range recordsPerSink {
				execTB(b, pool, `INSERT INTO olp.managed_export_deliveries(id,sink_id,event_id,stream,payload,next_attempt_at,expires_at)
 VALUES($1,$2,$3,'requests','{"ok":true}',$4,$5)`,
					uuid.NewString(), sinkID, uuid.NewString(), now.Add(-time.Second), now.Add(time.Hour))
			}
		}
		b.StartTimer()

		progress, err := w.Deliver(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if !progress {
			b.Fatal("expected progress=true")
		}
	}
}
