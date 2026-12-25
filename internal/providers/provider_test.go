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
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
	"github.com/tyk-swe/olp/internal/routing"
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
	queries []string
}

func (q *readOnlyQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	q.queries = append(q.queries, sql)
	if strings.Contains(sql, "FROM olp.projects") {
		return stubRow{values: []any{true}}
	}
	return stubRow{values: []any{}}
}

func (q *readOnlyQueryer) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	q.queries = append(q.queries, sql)
	return nil, fmt.Errorf("unexpected query %q", sql)
}

func newStatelessProbeService(policy *egress.Policy) *modelService {
	acc := &access.Server{}
	creds := &credentialService{access: acc}
	drafts := &Drafts{credentialService: creds, egress: policy}
	prober := probe.New(policy, func(string) string { return "" }, nil, nil)
	return &modelService{
		access:      acc,
		prober:      prober,
		credentials: creds,
		drafts:      drafts,
	}
}

func TestStatelessProbeConfiguration(t *testing.T) {
	t.Parallel()

	permissive := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	strict := &egress.Policy{Strict: true}
	owner := authz.Principal{User: authz.User{Role: authz.RoleOwner}, AllProjects: true}
	projectOperator := authz.Principal{User: authz.User{Role: authz.RoleOperator}, AllProjects: false}

	t.Run("valid probe succeeds with zero database writes", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models" {
				http.NotFound(w, r)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer sk-valid" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"}]}`))
		}))
		t.Cleanup(upstream.Close)

		svc := newStatelessProbeService(permissive)
		q := &readOnlyQueryer{}
		body := fmt.Sprintf(`{"configuration":{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":%q,"options":{}},"credential":"sk-valid","model":"gpt-4o"}`, upstream.URL)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/providers/probe", strings.NewReader(body))

		reply, err := svc.probeConfigurationWithQueryer(req, owner, q)
		if err != nil {
			t.Fatalf("probeConfigurationWithQueryer() error = %v", err)
		}
		if reply.Status != http.StatusOK {
			t.Fatalf("status = %d, want 200", reply.Status)
		}
		got, ok := reply.Body.(statelessProbeReply)
		if !ok {
			t.Fatalf("body type = %T, want statelessProbeReply", reply.Body)
		}
		if !got.Succeeded {
			t.Fatalf("Succeeded = false, detail = %q", got.Detail)
		}
		if got.DiscoveredModels == nil || *got.DiscoveredModels != 2 {
			t.Fatalf("DiscoveredModels = %v, want 2", got.DiscoveredModels)
		}
		if len(q.queries) != 0 {
			t.Fatalf("expected zero DB queries for global non-plugin probe, got %v", q.queries)
		}
	})

	t.Run("upstream auth failure returns succeeded=false without DB writes", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
		}))
		t.Cleanup(upstream.Close)

		svc := newStatelessProbeService(permissive)
		q := &readOnlyQueryer{}
		body := fmt.Sprintf(`{"configuration":{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":%q,"options":{}},"credential":"sk-bad"}`, upstream.URL)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/providers/probe", strings.NewReader(body))

		reply, err := svc.probeConfigurationWithQueryer(req, owner, q)
		if err != nil {
			t.Fatalf("probeConfigurationWithQueryer() error = %v", err)
		}
		got := reply.Body.(statelessProbeReply)
		if got.Succeeded {
			t.Fatalf("Succeeded = true, want false")
		}
		if got.DiscoveredModels != nil {
			t.Fatalf("DiscoveredModels = %v, want nil", got.DiscoveredModels)
		}
		if got.Detail == "" {
			t.Fatal("Detail is empty, want classified auth failure")
		}
		if len(q.queries) != 0 {
			t.Fatalf("expected zero DB queries, got %v", q.queries)
		}
	})

	t.Run("blocks SSRF endpoints under strict egress policy", func(t *testing.T) {
		t.Parallel()
		svc := newStatelessProbeService(strict)
		q := &readOnlyQueryer{}
		body := `{"configuration":{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":"https://169.254.169.254/latest/meta-data","options":{}},"credential":"sk-test"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/providers/probe", strings.NewReader(body))

		_, err := svc.probeConfigurationWithQueryer(req, owner, q)
		ve, ok := errors.AsType[*routing.ValidationError](err)
		if !ok || ve.Field != "configuration.endpoint" {
			t.Fatalf("err = %#v, want validation error on configuration.endpoint", err)
		}
	})

	t.Run("rejects grant-authenticated providers", func(t *testing.T) {
		t.Parallel()
		svc := newStatelessProbeService(permissive)
		raw, err := json.Marshal(connection.Configuration{
			Identity: config.Identity[*string]{
				Kind:            connectors.KindPlugin,
				AuthMode:        connectors.AuthGrant,
				ProfileID:       "codex-oauth",
				ProfileRevision: "1",
				Endpoint:        new("https://api.example.com/v1"),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := connection.Load(raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/providers/probe", nil)

		_, err = svc.executeStatelessProbe(req, prepared, nil, nil)
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != http.StatusUnprocessableEntity {
			t.Fatalf("err = %#v, want 422 problem for grant auth mode", err)
		}
	})

	t.Run("rejects saved network credential references", func(t *testing.T) {
		t.Parallel()
		svc := newStatelessProbeService(permissive)
		q := &readOnlyQueryer{}
		body := `{"configuration":{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:8080/v1","options":{"network":{"credential_id":"018f1f77-9823-7b8a-b847-3658e91e4d03"}}},"credential":"sk-test"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/providers/probe", strings.NewReader(body))

		_, err := svc.probeConfigurationWithQueryer(req, owner, q)
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != http.StatusUnprocessableEntity {
			t.Fatalf("err = %#v, want 422 problem for saved network credential", err)
		}
	})

	t.Run("enforces settings authority for external credential references", func(t *testing.T) {
		t.Parallel()
		svc := newStatelessProbeService(permissive)
		q := &readOnlyQueryer{}
		body := `{"configuration":{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:8080/v1","options":{}},"credential_reference":{"store":"gcp","secret_id":"projects/demo/secrets/api-key","version":"1"}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/providers/probe", strings.NewReader(body))

		_, err := svc.probeConfigurationWithQueryer(req, projectOperator, q)
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != http.StatusForbidden {
			t.Fatalf("err = %#v, want 403 forbidden for operator using external secret reference", err)
		}
	})
}
