package geministate

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/batches/upstream"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
)

func TestBatchRepliesNamingAnotherBatchOrInputAreRefusedAndAcceptedOnesShowOnlyCallerFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, nestedName, rootInput string
		valid                       bool
	}{
		{"matching references", "batches/native", "files/native-input", true},
		{"mismatched nested name", "batches/unrelated", "files/native-input", false},
		{"conflicting input alias", "batches/native", "files/unrelated", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := fmt.Appendf(nil, `{"name":"batches/native","metadata":{"name":%q,"state":"BATCH_STATE_RUNNING","inputConfig":{"fileName":"files/native-input"}},"input_config":{"file_name":%q}}`, tc.nestedName, tc.rootInput)
			batch, err := upstream.DecodeGeminiBatch(body)
			if err != nil {
				t.Fatalf("could not decode the provider reply: %v", err)
			}
			object, _, err := acceptResult(body, batch, "gemini-model", inputNames{Local: "files/local-input", Upstream: "files/native-input"})
			if (err == nil) != tc.valid {
				t.Fatalf("acceptance error is %v, want accepted=%v", err, tc.valid)
			}
			if !tc.valid {
				return
			}
			projected, err := object.project("local", "route", nil)
			if err != nil || bytes.Contains(projected, []byte("native-input")) || bytes.Count(projected, []byte("files/local-input")) != 2 {
				t.Fatalf("projection is %s, %v, want both input references naming the caller's file", projected, err)
			}
		})
	}
}

type stubDigester struct {
	called  bool
	purpose secrets.DigestPurpose
	value   string
}

func (d *stubDigester) Digest(purpose secrets.DigestPurpose, value string) []byte {
	d.called = true
	d.purpose = purpose
	d.value = value
	return []byte("digest-" + value)
}

func TestSurfaceGuardsNilStoreAndSpoolAndWiresDigester(t *testing.T) {
	t.Parallel()
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	store := &resources.Store{}
	digester := &stubDigester{}

	for _, tc := range []struct {
		name  string
		store *resources.Store
		spool *staging.Spool
	}{
		{"nil store", nil, spool},
		{"nil spool", store, nil},
		{"both nil", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := New(nil, tc.store, tc.spool, digester)
			if s != nil {
				t.Fatalf("New returned %+v, want nil", s)
			}
			if actions := s.Actions(); actions != nil {
				t.Fatalf("Actions() = %v, want nil", actions)
			}
			mux := http.NewServeMux()
			s.Register(mux)
		})
	}

	if actions := (&Surface{}).Actions(); actions != nil {
		t.Fatalf("zero Surface Actions() = %v, want nil", actions)
	}

	s := New(nil, store, spool, digester)
	if s == nil {
		t.Fatal("New returned nil with valid store and spool")
	}
	actions := s.Actions()
	if actions["batchGenerateContent"] == nil {
		t.Fatal("Actions() missing batchGenerateContent handler")
	}
	got, ok := s.state.lineDigest("line-1")
	if !ok || !digester.called || digester.purpose != secrets.BatchLineDigest || digester.value != "line-1" || string(got) != "digest-line-1" {
		t.Fatalf("lineDigest = %q, %v (digester=%+v), want configured digester output", got, ok, digester)
	}
}
