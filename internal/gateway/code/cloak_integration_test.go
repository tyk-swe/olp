package code

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type fakeRuntime struct {
	rel          *release.Release
	refusedCreds []string
}

func (f *fakeRuntime) Release() *release.Release              { return f.rel }
func (f *fakeRuntime) RoutingInputs() *signals.Inputs         { return nil }
func (f *fakeRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (f *fakeRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return nil, 0, nil
}
func (f *fakeRuntime) NetworkSecret(context.Context, *release.Release, string, string) ([]byte, error) {
	return nil, nil
}
func (f *fakeRuntime) CredentialRefused(credentialID string, _ int64) {
	f.refusedCreds = append(f.refusedCreds, credentialID)
}

func newTestForwarder(ledger Ledger, rt Runtime, now time.Time) *Forwarder {
	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	f := New(Dependencies{
		Services:      Services{Ledger: ledger},
		Runtime:       rt,
		Egress:        policy,
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:           func() time.Time { return now },
		HeaderTimeout: 5 * time.Second,
	})
	f.retrySleep = func(context.Context, time.Duration) error { return nil }
	return f
}

func gzipBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(plain); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}
