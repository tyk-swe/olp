package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
)

type stubRow struct {
	values []any
}

func (r stubRow) Scan(dest ...any) error {
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan dest count %d != values count %d", len(dest), len(r.values))
	}
	for i, src := range r.values {
		switch d := dest[i].(type) {
		case *string:
			*d = src.(string)
		case **string:
			if src == nil {
				*d = nil
			} else {
				v := src.(string)
				*d = &v
			}
		case *providerState:
			*d = src.(providerState)
		case *bool:
			*d = src.(bool)
		case *int64:
			*d = src.(int64)
		case **int:
			if src == nil {
				*d = nil
			} else {
				v := src.(int)
				*d = &v
			}
		case *time.Time:
			*d = src.(time.Time)
		case **time.Time:
			if src == nil {
				*d = nil
			} else {
				v := src.(time.Time)
				*d = &v
			}
		case *[]byte:
			if src == nil {
				*d = nil
			} else {
				*d = src.([]byte)
			}
		default:
			return fmt.Errorf("unsupported dest type %T at index %d", dest[i], i)
		}
	}
	return nil
}

func TestScanSummaryMatchesScanDetail(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 1, 12, 30, 0, 0, time.FixedZone("UTC+2", 2*3600))
	probeAt := now.Add(-5 * time.Minute)
	strictEgress := &egress.Policy{Strict: true}
	permissiveEgress := &egress.Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}

	cases := []struct {
		name             string
		policy           *egress.Policy
		kind             string
		state            providerState
		configJSON       string
		usableCredential bool
		wantVendor       string
		wantVendorNil    bool
		wantReady        bool
	}{
		{
			name:             "active openai with explicit vendor and usable credential",
			policy:           strictEgress,
			kind:             "openai",
			state:            stateActive,
			configJSON:       `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"vendor_id":"openai"}}`,
			usableCredential: true,
			wantVendor:       "openai",
			wantReady:        true,
		},
		{
			name:             "draft openai missing vendor defaults to openai and missing credential is not ready",
			policy:           strictEgress,
			kind:             "openai",
			state:            stateDraft,
			configJSON:       `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{}}`,
			usableCredential: false,
			wantVendor:       "openai",
			wantReady:        false,
		},
		{
			name:             "credential-free provider ready without credential",
			policy:           permissiveEgress,
			kind:             "openai_compatible",
			state:            stateDraft,
			configJSON:       `{"kind":"openai_compatible","auth_mode":"none","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:8080/v1","options":{}}`,
			usableCredential: false,
			wantVendor:       "openai_compatible",
			wantReady:        true,
		},
		{
			name:             "plain HTTP rejected when egress policy tightens to strict",
			policy:           strictEgress,
			kind:             "openai_compatible",
			state:            stateDraft,
			configJSON:       `{"kind":"openai_compatible","auth_mode":"none","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:8080/v1","options":{}}`,
			usableCredential: false,
			wantVendor:       "openai_compatible",
			wantReady:        false,
		},
		{
			name:             "socks5h proxy rejected in strict egress mode",
			policy:           strictEgress,
			kind:             "openai",
			state:            stateActive,
			configJSON:       `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"network":{"proxy_url":"socks5h://proxy.example.com:1080"}}}`,
			usableCredential: true,
			wantVendor:       "openai",
			wantReady:        false,
		},
		{
			name:             "default endpoint resolved for vertex ai when endpoint omitted",
			policy:           strictEgress,
			kind:             "vertex_ai",
			state:            stateActive,
			configJSON:       `{"kind":"vertex_ai","auth_mode":"adc","profile_id":"vertex-gemini","profile_revision":"1","cloud_region":"us-central1","cloud_project":"my-project","options":{}}`,
			usableCredential: false,
			wantVendor:       vendors.DefaultFor("vertex_ai"),
			wantReady:        true,
		},
		{
			name:             "null network option treated as nil",
			policy:           strictEgress,
			kind:             "openai",
			state:            stateActive,
			configJSON:       `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"network":null}}`,
			usableCredential: true,
			wantVendor:       "openai",
			wantReady:        true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			drafts := &Drafts{egress: tc.policy}

			var rawDoc struct {
				AuthMode     string `json:"auth_mode"`
				Endpoint     string `json:"endpoint"`
				ProfileID    string `json:"profile_id"`
				CloudRegion  string `json:"cloud_region"`
				CloudProject string `json:"cloud_project"`
				Options      struct {
					VendorID *string         `json:"vendor_id"`
					Network  json.RawMessage `json:"network"`
				} `json:"options"`
			}
			if err := json.Unmarshal([]byte(tc.configJSON), &rawDoc); err != nil {
				t.Fatal(err)
			}

			var vendorArg any
			if rawDoc.Options.VendorID != nil {
				vendorArg = *rawDoc.Options.VendorID
			}
			var networkArg any
			if len(rawDoc.Options.Network) > 0 {
				networkArg = []byte(rawDoc.Options.Network)
			}

			summaryRow := stubRow{values: []any{
				"prov-1", "Provider 1", tc.kind, tc.state, "etag-1", false, 2,
				probeAt, "succeeded", now, now, "proj-1",
				"Project One", "owner@example.com",
				int64(10), int64(8), int64(20), int64(5),
				tc.usableCredential, vendorArg, rawDoc.AuthMode, rawDoc.Endpoint, rawDoc.ProfileID, rawDoc.CloudRegion, rawDoc.CloudProject, networkArg,
			}}

			gotSummary, err := drafts.scanSummary(summaryRow)
			if err != nil {
				t.Fatalf("scanSummary() error = %v", err)
			}

			detailRow := stubRow{values: []any{
				"prov-1", "Provider 1", tc.kind, tc.state, []byte(tc.configJSON), "etag-1", "slots-etag-1", false, 2, "rev-2",
				probeAt, "succeeded", "ok", "user-1", now, now, "proj-1", nil,
				"Project One", "owner@example.com",
				int64(10), int64(8), int64(20), int64(5),
				"cred-1", 1, tc.usableCredential, "cred-1", 1,
			}}

			gotDetail, err := drafts.scanDetail(detailRow)
			if err != nil {
				t.Fatalf("scanDetail() error = %v", err)
			}

			summaryBytes, err := json.Marshal(gotSummary)
			if err != nil {
				t.Fatal(err)
			}
			detailSummaryBytes, err := json.Marshal(gotDetail.providerSummary)
			if err != nil {
				t.Fatal(err)
			}
			if string(summaryBytes) != string(detailSummaryBytes) {
				t.Fatalf("JSON mismatch:\nscanSummary: %s\nscanDetail:  %s", summaryBytes, detailSummaryBytes)
			}
			if gotSummary.ConnectorReady != tc.wantReady {
				t.Fatalf("ConnectorReady = %v, want %v", gotSummary.ConnectorReady, tc.wantReady)
			}
			if tc.wantVendorNil {
				if gotSummary.VendorID != nil {
					t.Fatalf("VendorID = %q, want nil", *gotSummary.VendorID)
				}
			} else if gotSummary.VendorID == nil || *gotSummary.VendorID != tc.wantVendor {
				gotVendor := "<nil>"
				if gotSummary.VendorID != nil {
					gotVendor = *gotSummary.VendorID
				}
				t.Fatalf("VendorID = %q, want %q", gotVendor, tc.wantVendor)
			}
		})
	}
}

func TestScanSummaryPluginProviderVendorNil(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	drafts := &Drafts{egress: &egress.Policy{Strict: true}}
	row := stubRow{values: []any{
		"prov-plugin", "Plugin Provider", "plugin", stateActive, "etag-1", false, 1,
		nil, nil, now, now, nil,
		nil, "owner@example.com",
		int64(2), int64(2), int64(4), int64(2),
		true, nil, "api_key", "https://plugin.example.com/v1", "plugin-profile", "", "", nil,
	}}
	got, err := drafts.scanSummary(row)
	if err != nil {
		t.Fatalf("scanSummary() error = %v", err)
	}
	if got.VendorID != nil {
		t.Fatalf("plugin VendorID = %q, want nil", *got.VendorID)
	}
	if !got.ConnectorReady {
		t.Fatalf("plugin ConnectorReady = false, want true")
	}
}

func buildLargeConfigJSON(modelCount int) []byte {
	var b strings.Builder
	b.WriteString(`{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"vendor_id":"openai","models":{`)
	for i := range modelCount {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"model-%04d":{"context_window":128000,"max_output_tokens":16384,"input_price_per_million":"2.50","output_price_per_million":"10.00","notes":"model metadata payload for benchmark"}`, i)
	}
	b.WriteString(`}}}`)
	return []byte(b.String())
}

func BenchmarkScanSummaryVsScanDetail(b *testing.B) {
	now := time.Now().UTC()
	largeConfig := buildLargeConfigJSON(1000)
	drafts := &Drafts{egress: &egress.Policy{Strict: true}}

	summaryRow := stubRow{values: []any{
		"prov-1", "Provider 1", "openai", stateActive, "etag-1", false, 1,
		now, "succeeded", now, now, "proj-1",
		"Project One", "owner@example.com",
		int64(1000), int64(1000), int64(2000), int64(500),
		true, "openai", "api_key", "https://api.openai.com/v1", "openai-chat", "", "", nil,
	}}

	detailRow := stubRow{values: []any{
		"prov-1", "Provider 1", "openai", stateActive, largeConfig, "etag-1", "slots-etag-1", false, 1, "rev-1",
		now, "succeeded", "ok", "user-1", now, now, "proj-1", nil,
		"Project One", "owner@example.com",
		int64(1000), int64(1000), int64(2000), int64(500),
		"cred-1", 1, true, "cred-1", 1,
	}}

	b.Run("scanSummary", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := drafts.scanSummary(summaryRow); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("scanDetail", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := drafts.scanDetail(detailRow); err != nil {
				b.Fatal(err)
			}
		}
	})
}

type readOnlyQueryer struct {
	writes int
}

func (q *readOnlyQueryer) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	q.writes++
	return pgconn.CommandTag{}, errors.New("unexpected database write during stateless probe")
}

func (q *readOnlyQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (q *readOnlyQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return errRow{err: pgx.ErrNoRows}
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

func newTestModelService(policy *egress.Policy) *modelService {
	creds := &credentialService{}
	return &modelService{
		prober:      probe.New(policy, func(string) string { return "" }, nil, nil),
		credentials: creds,
		drafts:      &Drafts{credentialService: creds, egress: policy},
	}
}

func TestStatelessDraftProbe(t *testing.T) {
	t.Parallel()

	permissive := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	owner := authz.Principal{User: authz.User{Role: authz.RoleOwner}, AllProjects: true}
	operator := authz.Principal{User: authz.User{Role: authz.RoleOperator}}

	t.Run("valid probe succeeds with zero database writes", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer sk-valid" {
				http.Error(w, "bad key", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"}]}`))
		}))
		t.Cleanup(upstream.Close)

		svc := newTestModelService(permissive)
		q := &readOnlyQueryer{}
		input := probeDraftRequest{
			Configuration: connection.Configuration{
				Identity: config.Identity[*string]{
					Kind:            connectors.KindOpenAICompatible,
					AuthMode:        connectors.AuthAPIKey,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        new(upstream.URL),
				},
			},
			Credential: new("sk-valid"),
		}
		credential, err := decodeCredential(input.Credential, input.CredentialReference)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := svc.validateDraftProbe(t.Context(), q, owner, input, credential)
		if err != nil {
			t.Fatalf("validateDraftProbe() error = %v", err)
		}
		reply, err := svc.runDraftProbe(t.Context(), prepared, credential, input.Model)
		if err != nil {
			t.Fatalf("runDraftProbe() error = %v", err)
		}
		if !reply.Succeeded {
			t.Fatalf("reply.Succeeded = false, detail = %q", reply.Detail)
		}
		if reply.DiscoveredModels == nil || *reply.DiscoveredModels != 2 {
			t.Fatalf("reply.DiscoveredModels = %v, want 2", reply.DiscoveredModels)
		}
		if q.writes != 0 {
			t.Fatalf("database writes = %d, want 0", q.writes)
		}
	})

	t.Run("upstream auth failure returns classified failure without leaking body", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"message":"sk-secret-echoed"}}`, http.StatusUnauthorized)
		}))
		t.Cleanup(upstream.Close)

		svc := newTestModelService(permissive)
		q := &readOnlyQueryer{}
		input := probeDraftRequest{
			Configuration: connection.Configuration{
				Identity: config.Identity[*string]{
					Kind:            connectors.KindOpenAICompatible,
					AuthMode:        connectors.AuthAPIKey,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        new(upstream.URL),
				},
			},
			Credential: new("sk-bad"),
		}
		credential, err := decodeCredential(input.Credential, nil)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := svc.validateDraftProbe(t.Context(), q, owner, input, credential)
		if err != nil {
			t.Fatalf("validateDraftProbe() error = %v", err)
		}
		reply, err := svc.runDraftProbe(t.Context(), prepared, credential, nil)
		if err != nil {
			t.Fatalf("runDraftProbe() error = %v", err)
		}
		if reply.Succeeded {
			t.Fatal("reply.Succeeded = true, want false")
		}
		if reply.DiscoveredModels != nil {
			t.Fatalf("reply.DiscoveredModels = %v, want nil", *reply.DiscoveredModels)
		}
		if !strings.Contains(reply.Detail, "HTTP 401") || strings.Contains(reply.Detail, "sk-secret-echoed") {
			t.Fatalf("reply.Detail = %q, want safe HTTP 401 message", reply.Detail)
		}
		if q.writes != 0 {
			t.Fatalf("database writes = %d, want 0", q.writes)
		}
	})

	t.Run("blocks SSRF loopback endpoint under strict egress policy", func(t *testing.T) {
		t.Parallel()
		svc := newTestModelService(&egress.Policy{Strict: true})
		q := &readOnlyQueryer{}
		input := probeDraftRequest{
			Configuration: connection.Configuration{
				Identity: config.Identity[*string]{
					Kind:            connectors.KindOpenAICompatible,
					AuthMode:        connectors.AuthAPIKey,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        new("http://127.0.0.1:8080/v1"),
				},
			},
			Credential: new("sk-test"),
		}
		credential := secrets.Sealed{Secret: "sk-test"}
		_, err := svc.validateDraftProbe(t.Context(), q, owner, input, credential)
		prob, ok := httpkit.ProblemFor(err)
		if !ok || prob.Status != 422 {
			t.Fatalf("validateDraftProbe() err = %#v, want 422 problem", err)
		}
		if q.writes != 0 {
			t.Fatalf("database writes = %d, want 0", q.writes)
		}
	})

	t.Run("rejects grant-enrolled providers", func(t *testing.T) {
		t.Parallel()
		svc := newTestModelService(permissive)
		q := &readOnlyQueryer{}
		input := probeDraftRequest{
			Configuration: connection.Configuration{
				Identity: config.Identity[*string]{
					Kind:            connectors.KindOpenAICompatible,
					AuthMode:        connectors.AuthGrant,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        new("http://127.0.0.1:8080/v1"),
				},
			},
		}
		_, err := svc.validateDraftProbe(t.Context(), q, owner, input, nil)
		prob, ok := httpkit.ProblemFor(err)
		if !ok || prob.Status != 422 {
			t.Fatalf("validateDraftProbe() err = %#v, want 422 problem", err)
		}
		stored, err := json.Marshal(connection.Configuration{
			Identity: config.Identity[*string]{
				Kind:            connectors.KindPlugin,
				AuthMode:        connectors.AuthGrant,
				ProfileID:       "plugin-profile",
				ProfileRevision: "1",
				Endpoint:        new("https://example.test/v1"),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := connection.Load(stored, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = checkDraftProbeConfiguration(prepared.Document(), nil)
		prob, ok = httpkit.ProblemFor(err)
		if !ok || prob.Status != 422 || prob.Code != "grant_enrollment_required" {
			t.Fatalf("checkDraftProbeConfiguration() err = %#v, want 422 grant_enrollment_required", err)
		}
	})

	t.Run("rejects saved network credential references", func(t *testing.T) {
		t.Parallel()
		svc := newTestModelService(permissive)
		q := &readOnlyQueryer{}
		input := probeDraftRequest{
			Configuration: connection.Configuration{
				Identity: config.Identity[*string]{
					Kind:            connectors.KindOpenAICompatible,
					AuthMode:        connectors.AuthAPIKey,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        new("http://127.0.0.1:8080/v1"),
				},
				Options: connection.Options{
					Network: &egress.ConnectionOptions{CredentialID: "11111111-1111-1111-1111-111111111111"},
				},
			},
		}
		_, err := svc.validateDraftProbe(t.Context(), q, owner, input, secrets.Sealed{Secret: "sk-test"})
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != 422 {
			t.Fatalf("validateDraftProbe() err = %#v, want 422 problem", err)
		}
		if prob.Field != "configuration.options.network.credential_id" {
			t.Fatalf("prob.Field = %q, want configuration.options.network.credential_id", prob.Field)
		}
	})

	t.Run("enforces settings authority for external secret references", func(t *testing.T) {
		t.Parallel()
		svc := newTestModelService(permissive)
		q := &readOnlyQueryer{}
		input := probeDraftRequest{
			Configuration: connection.Configuration{
				Identity: config.Identity[*string]{
					Kind:            connectors.KindOpenAICompatible,
					AuthMode:        connectors.AuthAPIKey,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        new("http://127.0.0.1:8080/v1"),
				},
			},
		}
		ext := secrets.External{Reference: store.Reference{Store: "aws", SecretID: "prod/openai", Version: "1"}}
		_, err := svc.validateDraftProbe(t.Context(), q, operator, input, ext)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != 403 {
			t.Fatalf("validateDraftProbe() err = %#v, want 403 problem", err)
		}
	})
}
