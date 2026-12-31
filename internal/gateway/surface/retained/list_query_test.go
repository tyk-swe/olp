package retained

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestRetainedListQueryAllowlistAllTopLevelEndpoints(t *testing.T) {
	t.Parallel()

	unsupported := []string{"before", "before_id", "purpose", "source", "filter", "unknown_key"}

	var listEndpoints []retained.Endpoint
	for _, endpoint := range retained.Endpoints() {
		if endpoint.Action == "list" && len(endpoint.Ancestors) == 0 {
			listEndpoints = append(listEndpoints, endpoint)
		}
	}
	// Also cover the generic Anthropic after_id branch in retainedListParameters.
	listEndpoints = append(listEndpoints, retained.Endpoint{
		Family: retained.Family{Operation: "generic_anthropic", Surface: "anthropic", Path: "/anthropic/v1/items", Kind: "anthropic_item"},
		Action: "list",
		Method: http.MethodGet,
	})

	for _, endpoint := range listEndpoints {
		t.Run(endpoint.Surface+"/"+endpoint.Kind, func(t *testing.T) {
			t.Parallel()

			if endpoint.Operation == "agent_resource" {
				for _, key := range slices.Concat(unsupported, []string{"order", "limit", "pageSize"}) {
					err := agentQuery(url.Values{key: {"val"}}, true)
					assertUnsupportedListParam(t, err, key)
				}
				// Deterministic ordering when multiple unsupported parameters are supplied.
				err := agentQuery(url.Values{"source": {"user"}, "before": {"id1"}, "filter": {"active"}}, true)
				assertUnsupportedListParam(t, err, "before")

				// Valid Gemini agent list query parameters are accepted.
				if err := agentQuery(url.Values{"page_size": {"10"}, "page_token": {"tok"}, "key": {"secret"}}, true); err != nil {
					t.Fatalf("valid agent list query rejected: %v", err)
				}
				// Non-list agent endpoints keep existing behavior.
				nonListErr := agentQuery(url.Values{"filter": {"x"}}, false)
				if nonListErr == nil || nonListErr.Status != http.StatusBadRequest || nonListErr.Code != "unsupported_parameter" {
					t.Fatalf("non-list agentQuery returned %+v, want 400 unsupported_parameter", nonListErr)
				}
				return
			}

			sizeParam, cursorParam := retainedListParameters(endpoint)
			rejected := slices.Clone(unsupported)
			if endpoint.Surface != "gemini" {
				rejected = append(rejected, "key")
			}
			if endpoint.Surface != "anthropic" || endpoint.Operation != "skill" {
				rejected = append(rejected, "beta")
			}
			for _, candidate := range []string{"limit", "pageSize", "after", "after_id", "page", "pageToken"} {
				if candidate != sizeParam && candidate != cursorParam {
					rejected = append(rejected, candidate)
				}
			}

			for _, key := range rejected {
				req := httptest.NewRequest(http.MethodGet, endpoint.Path+"?"+key+"=val", nil)
				var captured *fault.Error
				// Nil store and kernel ensure refusal happens before any local scan,
				// ReserveRetainedPage call, or upstream HTTP request.
				status := (surface{}).listRetainedGeneric(httptest.NewRecorder(), req, &kernel.Run{}, authority.Authority{}, endpoint, func(err *fault.Error) {
					captured = err
				})
				if status != http.StatusBadRequest {
					t.Fatalf("%s?%s=val status = %d, want 400", endpoint.Path, key, status)
				}
				assertUnsupportedListParam(t, captured, key)
			}

			// Deterministic ordering when multiple unsupported parameters are supplied.
			multiReq := httptest.NewRequest(http.MethodGet, endpoint.Path+"?source=user&before=id1&filter=active&"+sizeParam+"=10", nil)
			_, multiErr := readRetainedListQuery(multiReq, endpoint)
			assertUnsupportedListParam(t, multiErr, "before")
		})
	}
}

func assertUnsupportedListParam(t *testing.T, err *fault.Error, wantKey string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected 400 invalid_parameter for %q, got nil", wantKey)
	}
	if err.Status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (err=%+v)", err.Status, err)
	}
	if err.Code != "invalid_parameter" {
		t.Fatalf("code = %q, want invalid_parameter (err=%+v)", err.Code, err)
	}
	if err.Param == nil || *err.Param != wantKey {
		t.Fatalf("param = %v, want %q", err.Param, wantKey)
	}
	if !strings.Contains(err.Message, wantKey) {
		t.Fatalf("message = %q, want it to name unsupported parameter %q", err.Message, wantKey)
	}
}

func TestRetainedListQueryValidParametersAndParsing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		endpoint  retained.Endpoint
		target    string
		wantLimit int
		wantCur   string
		wantAsc   bool
		wantBeta  bool
	}{
		{
			name:      "openai valid pagination",
			endpoint:  retained.Endpoint{Family: retained.Family{Operation: "vector_store", Surface: "openai", Path: "/v1/vector_stores", Kind: "vector_store"}, Action: "list"},
			target:    "/v1/vector_stores?limit=25&after=vs_123&order=asc",
			wantLimit: 25,
			wantCur:   "vs_123",
			wantAsc:   true,
		},
		{
			name:      "anthropic skill valid pagination",
			endpoint:  retained.Endpoint{Family: retained.Family{Operation: "skill", Surface: "anthropic", Path: "/anthropic/v1/skills", Kind: "skill"}, Action: "list"},
			target:    "/anthropic/v1/skills?limit=15&page=cursor_1&order=desc",
			wantLimit: 15,
			wantCur:   "cursor_1",
			wantAsc:   false,
		},
		{
			name:      "anthropic skill valid pagination with beta=true",
			endpoint:  retained.Endpoint{Family: retained.Family{Operation: "skill", Surface: "anthropic", Path: "/anthropic/v1/skills", Kind: "skill"}, Action: "list"},
			target:    "/anthropic/v1/skills?beta=true&limit=15&page=cursor_1&order=desc",
			wantLimit: 15,
			wantCur:   "cursor_1",
			wantAsc:   false,
			wantBeta:  true,
		},
		{
			name:      "anthropic after_id valid pagination",
			endpoint:  retained.Endpoint{Family: retained.Family{Operation: "other", Surface: "anthropic", Path: "/anthropic/v1/other", Kind: "other"}, Action: "list"},
			target:    "/anthropic/v1/other?limit=10&after_id=id_9&order=asc",
			wantLimit: 10,
			wantCur:   "id_9",
			wantAsc:   true,
		},
		{
			name:      "gemini context cache valid pagination with key",
			endpoint:  retained.Endpoint{Family: retained.Family{Operation: "context_cache", Surface: "gemini", Path: "/gemini/v1beta/cachedContents", Kind: "context_cache"}, Action: "list"},
			target:    "/gemini/v1beta/cachedContents?pageSize=50&pageToken=tok_2&order=asc&key=secret",
			wantLimit: 50,
			wantCur:   "tok_2",
			wantAsc:   true,
		},
		{
			name:      "native vertex tuning valid pagination",
			endpoint:  retained.Endpoint{Family: retained.Family{Operation: "fine_tuning", Surface: "native", Path: "/native/vertex-tuning/jobs", Kind: "vertex_tuning_job"}, Action: "list"},
			target:    "/native/vertex-tuning/jobs?pageSize=30&pageToken=tok_3&order=desc",
			wantLimit: 30,
			wantCur:   "tok_3",
			wantAsc:   false,
		},
		{
			name:      "defaults when omitted",
			endpoint:  retained.Endpoint{Family: retained.Family{Operation: "fine_tuning", Surface: "openai", Path: "/v1/fine_tuning/jobs", Kind: "fine_tuning_job"}, Action: "list"},
			target:    "/v1/fine_tuning/jobs",
			wantLimit: 20,
			wantCur:   "",
			wantAsc:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.Header.Set(kernel.StateRouteHeader, " my-route ")
			got, err := readRetainedListQuery(req, tc.endpoint)
			if err != nil {
				t.Fatalf("readRetainedListQuery(%s) failed: %+v", tc.target, err)
			}
			if got.limit != tc.wantLimit || got.cursor != tc.wantCur || got.ascending != tc.wantAsc || got.beta != tc.wantBeta || got.route != "my-route" {
				t.Fatalf("got %+v, want limit=%d cursor=%q asc=%v beta=%v route=my-route", got, tc.wantLimit, tc.wantCur, tc.wantAsc, tc.wantBeta)
			}
		})
	}

	// Preserve existing value validation rules for allowed parameters.
	openAI := retained.Endpoint{Family: retained.Family{Operation: "vector_store", Surface: "openai", Path: "/v1/vector_stores", Kind: "vector_store"}, Action: "list"}
	for _, target := range []string{
		"/v1/vector_stores?order=sideways",
		"/v1/vector_stores?limit=0",
		"/v1/vector_stores?limit=1001",
		"/v1/vector_stores?limit=abc",
	} {
		_, err := readRetainedListQuery(httptest.NewRequest(http.MethodGet, target, nil), openAI)
		if err == nil || err.Status != http.StatusBadRequest || err.Code != "invalid_parameter" {
			t.Fatalf("%s returned %+v, want 400 invalid_parameter", target, err)
		}
	}

	// Reject malformed or non-true beta values on Anthropic Skills list.
	anthropicSkill := retained.Endpoint{Family: retained.Family{Operation: "skill", Surface: "anthropic", Path: "/anthropic/v1/skills", Kind: "skill"}, Action: "list"}
	for _, target := range []string{
		"/anthropic/v1/skills?beta=",
		"/anthropic/v1/skills?beta=false",
		"/anthropic/v1/skills?beta=true&beta=false",
		"/anthropic/v1/skills?beta=1",
	} {
		_, err := readRetainedListQuery(httptest.NewRequest(http.MethodGet, target, nil), anthropicSkill)
		if err == nil || err.Status != http.StatusBadRequest || err.Code != "invalid_parameter" {
			t.Fatalf("%s returned %+v, want 400 invalid_parameter", target, err)
		}
		if err.Param == nil || *err.Param != "beta" {
			t.Fatalf("%s param = %v, want %q", target, err.Param, "beta")
		}
	}
}

func TestRetainedListFanoutObjectURLsHaveNoQuery(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		endpoint   retained.Endpoint
		listTarget string
		provider   routing.Provider
		model      string
		upstreamID string
		wantPath   string
		wantQuery  string
	}{
		{
			name:       "openai vector_stores",
			endpoint:   retained.Endpoint{Family: retained.Family{Operation: "vector_store", Surface: "openai", Path: "/v1/vector_stores", Kind: "vector_store"}, Action: "list"},
			listTarget: "/v1/vector_stores?limit=10&after=vs_1&order=asc",
			provider: routing.Provider{
				Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-responses", ProfileRevision: "1", Endpoint: "https://api.openai.com/v1", AuthMode: "api_key"},
			},
			model:      "gpt-4o",
			upstreamID: "vs_upstream_1",
			wantPath:   "/v1/vector_stores/vs_upstream_1",
		},
		{
			name:       "anthropic skills",
			endpoint:   retained.Endpoint{Family: retained.Family{Operation: "skill", Surface: "anthropic", Path: "/anthropic/v1/skills", Kind: "skill"}, Action: "list"},
			listTarget: "/anthropic/v1/skills?limit=5&page=tok_1&order=desc",
			provider: routing.Provider{
				Identity: config.Identity[string]{Kind: "anthropic", ProfileID: "anthropic-messages", ProfileRevision: "1", Endpoint: "https://api.anthropic.com/v1", AuthMode: "api_key"},
			},
			model:      "claude-sonnet-4-5",
			upstreamID: "skill_upstream_1",
			wantPath:   "/v1/skills/skill_upstream_1",
		},
		{
			name:       "anthropic skills with beta=true",
			endpoint:   retained.Endpoint{Family: retained.Family{Operation: "skill", Surface: "anthropic", Path: "/anthropic/v1/skills", Kind: "skill"}, Action: "list"},
			listTarget: "/anthropic/v1/skills?beta=true&limit=5&page=tok_1&order=desc",
			provider: routing.Provider{
				Identity: config.Identity[string]{Kind: "anthropic", ProfileID: "anthropic-messages", ProfileRevision: "1", Endpoint: "https://api.anthropic.com/v1", AuthMode: "api_key"},
			},
			model:      "claude-sonnet-4-5",
			upstreamID: "skill_upstream_1",
			wantPath:   "/v1/skills/skill_upstream_1",
			wantQuery:  "beta=true",
		},
		{
			name:       "gemini cachedContents",
			endpoint:   retained.Endpoint{Family: retained.Family{Operation: "context_cache", Surface: "gemini", Path: "/gemini/v1beta/cachedContents", Kind: "context_cache"}, Action: "list"},
			listTarget: "/gemini/v1beta/cachedContents?pageSize=10&pageToken=tok_2&order=asc&key=secret",
			provider: routing.Provider{
				Identity: config.Identity[string]{Kind: "gemini", ProfileID: "gemini-generation", ProfileRevision: "1", Endpoint: "https://generativelanguage.googleapis.com/v1beta", AuthMode: "api_key"},
			},
			model:      "gemini-2.5-flash",
			upstreamID: "cachedContents/cache_upstream_1",
			wantPath:   "/v1beta/cachedContents/cache_upstream_1",
		},
		{
			name:       "native vertex tuning jobs",
			endpoint:   retained.Endpoint{Family: retained.Family{Operation: "fine_tuning", Surface: "native", Path: "/native/vertex-tuning/jobs", Kind: "vertex_tuning_job"}, Action: "list"},
			listTarget: "/native/vertex-tuning/jobs?pageSize=10&pageToken=tok_3&order=desc",
			provider: routing.Provider{
				Identity: config.Identity[string]{Kind: "vertex_ai", ProfileID: "vertex-gemini", ProfileRevision: "1", Endpoint: "https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/publishers/google", AuthMode: "adc"},
			},
			model:      "gemini-2.5-flash",
			upstreamID: "projects/p/locations/us-central1/tuningJobs/12345",
			wantPath:   "/v1/projects/p/locations/us-central1/tuningJobs/12345",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			query, refusal := readRetainedListQuery(httptest.NewRequest(http.MethodGet, tc.listTarget, nil), tc.endpoint)
			if refusal != nil {
				t.Fatalf("readRetainedListQuery(%s) failed: %+v", tc.listTarget, refusal)
			}
			pin := &kernel.Pin{
				Binding: pinned.Binding{
					Provider: tc.provider,
					Model:    tc.model,
				},
			}
			rawURL, err := retainedObjectURL(tc.endpoint, pin, tc.upstreamID, query)
			if err != nil {
				t.Fatalf("retainedObjectURL failed: %v", err)
			}
			parsed, err := url.Parse(rawURL)
			if err != nil {
				t.Fatalf("url.Parse(%q) failed: %v", rawURL, err)
			}
			if parsed.RawQuery != tc.wantQuery {
				t.Fatalf("GET /{id} fanout URL %q query = %q, want %q", rawURL, parsed.RawQuery, tc.wantQuery)
			}
			if parsed.Path != tc.wantPath {
				t.Fatalf("GET /{id} fanout path = %q, want %q", parsed.Path, tc.wantPath)
			}
		})
	}
}
