package gemini

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
)

func TestBatchReplyIdentityAndFileMapping(t *testing.T) {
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
			s := newStateSurface(Dependencies{}, nil, tc.store, nil, nil, tc.spool, digester)
			if s.configured() {
				t.Fatalf("newStateSurface configured = true, want false")
			}
			mux := http.NewServeMux()
			s.register(mux)
		})
	}

	if (stateSurface{}).configured() {
		t.Fatal("zero stateSurface configured = true, want false")
	}

	s := newStateSurface(Dependencies{}, nil, store, nil, nil, spool, digester)
	if !s.configured() {
		t.Fatal("newStateSurface configured = false with valid store and spool")
	}
	got, ok := s.lineDigest("line-1")
	if !ok || !digester.called || digester.purpose != secrets.BatchLineDigest || digester.value != "line-1" || string(got) != "digest-line-1" {
		t.Fatalf("lineDigest = %q, %v (digester=%+v), want configured digester output", got, ok, digester)
	}
}

func TestBatchOutputProjectionRequiresAllLocalBindings(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"name":"batches/native","metadata":{"model":"models/private","state":"BATCH_STATE_SUCCEEDED","output":{"responsesFile":"files/first"}},"response":{"responsesFile":"files/second"}}`)
	batch, err := upstream.DecodeGeminiBatch(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		bindings map[string]string
		ok       bool
	}{
		{"partial", map[string]string{"files/first": "files/a"}, false},
		{"complete", map[string]string{"files/first": "files/a", "files/second": "files/b"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			object, err := prepareBatch(raw, batch, inputNames{})
			if err != nil {
				t.Fatal(err)
			}
			body, err := object.project("local", "route", tc.bindings)
			if !tc.ok {
				if err == nil || len(body) != 0 {
					t.Fatalf("exposed unbound output %s", body)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"files/a", "files/b", "models/route", "batches/local"} {
				if !bytes.Contains(body, []byte(name)) {
					t.Errorf("missing %s in %s", name, body)
				}
			}
		})
	}
}
