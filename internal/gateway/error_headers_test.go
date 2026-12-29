package gateway_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

var allOlpErrorHeaders = []string{
	"X-Olp-Attempts",
	"X-Olp-Retries",
	"X-Olp-Fallbacks",
	"X-Olp-Fallback-Reason",
	"X-Olp-Overhead-Duration-Ms",
	"X-Olp-Provider",
	"X-Olp-Upstream-Model",
	"X-Olp-Route-Revision",
	"X-Olp-Cost",
}

func assertNoOlpHeaders(t *testing.T, h http.Header) {
	t.Helper()
	for _, name := range allOlpErrorHeaders {
		if got := h.Get(name); got != "" {
			t.Errorf("unexpected header %s = %q on pre-dispatch rejection", name, got)
		}
	}
}

func assertOlpErrorTelemetry(t *testing.T, h http.Header, wantAttempts, wantRetries, wantFallbacks string, responseMetadata bool, wantVendor, wantModel, wantRevision string) {
	t.Helper()
	if got := h.Get("X-Olp-Attempts"); got != wantAttempts {
		t.Errorf("X-Olp-Attempts = %q, want %q", got, wantAttempts)
	}
	if got := h.Get("X-Olp-Retries"); got != wantRetries {
		t.Errorf("X-Olp-Retries = %q, want %q", got, wantRetries)
	}
	if got := h.Get("X-Olp-Fallbacks"); got != wantFallbacks {
		t.Errorf("X-Olp-Fallbacks = %q, want %q", got, wantFallbacks)
	}
	rawOverhead := h.Get("X-Olp-Overhead-Duration-Ms")
	if rawOverhead == "" {
		t.Errorf("missing X-Olp-Overhead-Duration-Ms header")
	} else if v, err := strconv.ParseInt(rawOverhead, 10, 64); err != nil || v < 0 {
		t.Errorf("X-Olp-Overhead-Duration-Ms = %q, want non-negative integer", rawOverhead)
	}
	if got := h.Get("X-Olp-Cost"); got != "" {
		t.Errorf("X-Olp-Cost = %q, want empty on error response", got)
	}
	if responseMetadata {
		if got := h.Get("X-Olp-Provider"); got != wantVendor {
			t.Errorf("X-Olp-Provider = %q, want %q", got, wantVendor)
		}
		if got := h.Get("X-Olp-Upstream-Model"); got != wantModel {
			t.Errorf("X-Olp-Upstream-Model = %q, want %q", got, wantModel)
		}
		if got := h.Get("X-Olp-Route-Revision"); got != wantRevision {
			t.Errorf("X-Olp-Route-Revision = %q, want %q", got, wantRevision)
		}
	} else {
		for _, name := range []string{"X-Olp-Provider", "X-Olp-Upstream-Model", "X-Olp-Route-Revision"} {
			if got := h.Get(name); got != "" {
				t.Errorf("gated header %s = %q, want empty when response_metadata is disabled", name, got)
			}
		}
	}
}

func TestMediaErrorHeaders(t *testing.T) {
	t.Parallel()

	for _, responseMetadata := range []bool{false, true} {
		label := "response_metadata=false"
		if responseMetadata {
			label = "response_metadata=true"
		}
		t.Run("attempt failure/"+label, func(t *testing.T) {
			t.Parallel()
			h := newSurfaceHarness(t, false)
			key := h.rt.keys[fullKey]
			key.Policy.ResponseMetadata = responseMetadata
			h.rt.keys[fullKey] = key

			var routeRev string
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				a.VendorID = "openai"
				a.Capabilities = []routing.Capability{{Model: modelA, Operation: string(media.OpImageGeneration), Surface: "openai", Mode: "unary"}}
				snapshot.Providers[a.ID] = a
				route := snapshot.Routes[routeSlug]
				route.Operations = []string{string(media.OpImageGeneration)}
				route.Targets = route.Targets[:1]
				routeRev = route.RevisionID
				snapshot.Routes[routeSlug] = route
			})

			reply, _ := scriptedMedia(t, []mediaReply{{
				status:      http.StatusTooManyRequests,
				contentType: "application/json",
				body:        `{"error":{"message":"rate limited","type":"rate_limit_error"}}`,
			}}, func() string { return h.upstream.URL })
			h.mock.answer("a", reply)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/v1/images/generations",
				strings.NewReader(`{"model":"`+routeSlug+`","prompt":"a red square"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			_, _ = io.ReadAll(resp.Body)
			<-h.returned

			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429", resp.StatusCode)
			}
			assertOlpErrorTelemetry(t, resp.Header, "1", "0", "0", responseMetadata, "openai", modelA, routeRev)
		})

		t.Run("deliverMedia write deadline failure/"+label, func(t *testing.T) {
			t.Parallel()
			h := newSurfaceHarness(t, false)
			key := h.rt.keys[fullKey]
			key.Policy.ResponseMetadata = responseMetadata
			h.rt.keys[fullKey] = key

			var routeRev string
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				a.VendorID = "openai"
				a.Capabilities = []routing.Capability{{Model: modelA, Operation: string(media.OpImageGeneration), Surface: "openai", Mode: "unary"}}
				snapshot.Providers[a.ID] = a
				route := snapshot.Routes[routeSlug]
				route.Operations = []string{string(media.OpImageGeneration)}
				route.Targets = route.Targets[:1]
				routeRev = route.RevisionID
				snapshot.Routes[routeSlug] = route
			})

			reply, _ := scriptedMedia(t, []mediaReply{{
				status:      http.StatusOK,
				contentType: "application/json",
				body:        `{"created":1700000000,"data":[{"b64_json":"` + onePixelPNGBase64 + `"}]}`,
			}}, func() string { return h.upstream.URL })
			h.mock.answer("a", reply)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/images/generations",
				bytes.NewBufferString(`{"model":"`+routeSlug+`","prompt":"a red square"}`))
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.server.Config.Handler.ServeHTTP(mediaDeadlineFailure{mediaReadDeadlineWriter{rec}}, req)
			<-h.returned

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body = %s", rec.Code, rec.Body.String())
			}
			assertOlpErrorTelemetry(t, rec.Header(), "1", "0", "0", responseMetadata, "openai", modelA, routeRev)
		})
	}

	t.Run("pre-dispatch rejections omit telemetry headers", func(t *testing.T) {
		t.Parallel()
		h := newSurfaceHarness(t, false)
		key := h.rt.keys[fullKey]
		key.Policy.ResponseMetadata = true
		h.rt.keys[fullKey] = key

		for _, tc := range []struct {
			name       string
			token      string
			body       string
			wantStatus int
		}{
			{name: "bad key", token: "olp_bad", body: `{"model":"` + routeSlug + `","prompt":"x"}`, wantStatus: http.StatusUnauthorized},
			{name: "malformed json", token: fullKey, body: "{", wantStatus: http.StatusBadRequest},
			{name: "unknown model", token: fullKey, body: `{"model":"does-not-exist","prompt":"x"}`, wantStatus: http.StatusNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/v1/images/generations", strings.NewReader(tc.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+tc.token)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				_, _ = io.ReadAll(resp.Body)
				<-h.returned

				if resp.StatusCode != tc.wantStatus {
					t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
				}
				assertNoOlpHeaders(t, resp.Header)
			})
		}
	})
}

func TestBedrockInvokeErrorHeaders(t *testing.T) {
	t.Parallel()

	for _, responseMetadata := range []bool{false, true} {
		label := "response_metadata=false"
		if responseMetadata {
			label = "response_metadata=true"
		}
		t.Run("post-attempt failure/"+label, func(t *testing.T) {
			t.Parallel()
			h := newSurfaceHarness(t, false)
			key := h.rt.keys[fullKey]
			key.Policy.ResponseMetadata = responseMetadata
			h.rt.keys[fullKey] = key

			var routeRev string
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				a.Kind = "bedrock"
				a.VendorID = "bedrock"
				a.ProfileID = "bedrock-invoke"
				a.ProfileRevision = connectors.ProfileRevision
				a.CloudRegion = "us-east-1"
				a.AuthMode = "static"
				a.Capabilities = []routing.Capability{{Model: modelA, Operation: "bedrock_invoke", Surface: "bedrock", Mode: "unary"}}
				snapshot.Providers[a.ID] = a
				route := snapshot.Routes[routeSlug]
				route.Operations = []string{"bedrock_invoke"}
				route.Targets = route.Targets[:1]
				routeRev = route.RevisionID
				snapshot.Routes[routeSlug] = route
			})
			// Provide valid AWS static credentials for SigV4 signing.
			old := h.rt.Release()
			aProvider := old.Snapshot().Provider(old.Snapshot().Route(routeSlug).Targets[0].ProviderID)
			creds := map[string][]byte{
				*aProvider.ActiveCredential: []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"TESTBEDROCKSECRET123456"}`),
			}
			for id, p := range old.Snapshot().Providers() {
				if id == aProvider.ID {
					continue
				}
				if s, ok := old.Credential(*p.ActiveCredential); ok {
					creds[*p.ActiveCredential] = s
				}
			}
			rel, err := release.NewRelease(uuid.NewString(), old.Sequence+1, old.Snapshot().Clone(), creds)
			if err != nil {
				t.Fatal(err)
			}
			h.rt.mu.Lock()
			h.rt.release = rel
			h.rt.mu.Unlock()

			h.mock.answer("a", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Amzn-Errortype", "ThrottlingException")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"message":"throttled"}`)
			})

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/bedrock/model/"+routeSlug+"/invoke",
				strings.NewReader(`{"anthropic_version":"bedrock-2023-05-31","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)
			<-h.returned

			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429; body = %s", resp.StatusCode, raw)
			}
			if got := resp.Header.Get("X-Amzn-Errortype"); got != "ThrottlingException" {
				t.Errorf("X-Amzn-Errortype = %q, want ThrottlingException", got)
			}
			assertOlpErrorTelemetry(t, resp.Header, "1", "0", "0", responseMetadata, "bedrock", modelA, routeRev)
		})
	}

	t.Run("pre-dispatch rejections omit telemetry headers", func(t *testing.T) {
		t.Parallel()
		h := newSurfaceHarness(t, false)
		key := h.rt.keys[fullKey]
		key.Policy.ResponseMetadata = true
		h.rt.keys[fullKey] = key

		for _, tc := range []struct {
			name       string
			path       string
			token      string
			wantStatus int
		}{
			{name: "bad key", path: "/bedrock/model/" + routeSlug + "/invoke", token: "olp_bad", wantStatus: http.StatusUnauthorized},
			{name: "unknown route", path: "/bedrock/model/missing-route/invoke", token: fullKey, wantStatus: http.StatusNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+tc.path, strings.NewReader(`{}`))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+tc.token)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				_, _ = io.ReadAll(resp.Body)
				<-h.returned

				if resp.StatusCode != tc.wantStatus {
					t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
				}
				assertNoOlpHeaders(t, resp.Header)
			})
		}
	})
}
