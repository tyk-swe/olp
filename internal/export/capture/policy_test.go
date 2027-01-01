package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/metric"
)

func validSettings() Settings {
	return Settings{
		ProjectID:   new(ids.New()),
		SampleRatio: "0.25",
		Include:     []Include{Input, Output},
		Redact:      []string{"pii_email"},
		KeyIDs:      []string{ids.New()},
		EndUsers:    []string{strings.Repeat("a", 64)},
		MaxBytes:    4096,
		Enabled:     true,
	}
}

func TestSettingsValidateBoundaries(t *testing.T) {
	t.Parallel()
	if err := validSettings().Validate(); err != nil {
		t.Fatalf("validSettings rejected: %v", err)
	}

	routeOnly := validSettings()
	routeOnly.ProjectID = nil
	routeOnly.Route = new("team-chat")
	if err := routeOnly.Validate(); err != nil {
		t.Fatalf("route-scoped settings rejected: %v", err)
	}

	tooManyDetectors := make([]string, guardrail.MaxEntries+1)
	for i := range tooManyDetectors {
		tooManyDetectors[i] = "detector-" + strconv.Itoa(i)
	}
	tooManyKeys := make([]string, maxSelectors+1)
	for i := range tooManyKeys {
		tooManyKeys[i] = ids.New()
	}

	invalidCases := map[string]func(*Settings){
		"neither project nor route":     func(s *Settings) { s.ProjectID, s.Route = nil, nil },
		"sample ratio above 1":          func(s *Settings) { s.SampleRatio = "1.000000001" },
		"sample ratio negative":         func(s *Settings) { s.SampleRatio = "-0.1" },
		"sample ratio over 9 decimals":  func(s *Settings) { s.SampleRatio = "0.1234567890" },
		"empty include":                 func(s *Settings) { s.Include = nil },
		"duplicate include":             func(s *Settings) { s.Include = []Include{Input, Input} },
		"unknown include value":         func(s *Settings) { s.Include = []Include{Include("headers")} },
		"too many redactors":            func(s *Settings) { s.Redact = tooManyDetectors },
		"case-insensitive dup redactor": func(s *Settings) { s.Redact = []string{"PII", "pii"} },
		"whitespace-padded redactor":    func(s *Settings) { s.Redact = []string{" pii "} },
		"control char in redactor":      func(s *Settings) { s.Redact = []string{"pii\n"} },
		"redactor over 100 runes":       func(s *Settings) { s.Redact = []string{strings.Repeat("x", 101)} },
		"too many key selectors":        func(s *Settings) { s.KeyIDs = tooManyKeys },
		"non-canonical key uuid":        func(s *Settings) { s.KeyIDs = []string{"not-a-uuid"} },
		"short end user digest":         func(s *Settings) { s.EndUsers = []string{strings.Repeat("a", 63)} },
		"uppercase end user digest":     func(s *Settings) { s.EndUsers = []string{strings.Repeat("A", 64)} },
		"maxBytes below minimum":        func(s *Settings) { s.MaxBytes = minPolicySize - 1 },
		"maxBytes above maximum":        func(s *Settings) { s.MaxBytes = maxRecord + 1 },
	}

	for name, mutate := range invalidCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := validSettings()
			mutate(&s)
			if err := s.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}
}

func TestActiveMatchesSelectors(t *testing.T) {
	t.Parallel()
	s := Settings{
		ProjectID: new("proj-a"),
		Route:     new("route-a"),
		KeyIDs:    []string{"key-1", "key-2"},
		EndUsers:  []string{"user-1"},
	}
	p := active{
		Policy:  Policy{Settings: s},
		keySet:  selectorSet(s.KeyIDs),
		userSet: selectorSet(s.EndUsers),
	}
	if !p.matches("proj-a", "route-a", "key-2", "user-1") {
		t.Fatal("exact match rejected")
	}
	if p.matches("proj-b", "route-a", "key-1", "user-1") {
		t.Error("mismatched project accepted")
	}
	if p.matches("proj-a", "route-b", "key-1", "user-1") {
		t.Error("mismatched route accepted")
	}
	if p.matches("proj-a", "route-a", "key-3", "user-1") {
		t.Error("unlisted key accepted")
	}
	if p.matches("proj-a", "route-a", "key-1", "user-2") {
		t.Error("unlisted end user accepted")
	}
	wildcard := active{
		Policy: Policy{Settings: Settings{ProjectID: new("proj-a")}},
	}
	if !wildcard.matches("proj-a", "any-route", "any-key", "any-user") {
		t.Error("unrestricted selectors did not match")
	}
	unscoped := active{}
	if !unscoped.matches("any-proj", "any-route", "any-key", "any-user") {
		t.Error("unscoped wildcard did not match")
	}
}

func TestCaptureDropMetrics(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"redaction_unavailable", "redaction_failed", "collector_limit", "too_large", "budget_exceeded", "queue_full", "spoiled", "empty", "stale", "client_opt_out"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			m := NewManager(nil, nil, "", nil, nil)
			policy := active{
				Policy: Policy{Settings: Settings{Include: []Include{Input}, MaxBytes: maxRecord}},
				ratio:  big.NewRat(1, 1), redaction: unredacted{},
			}
			project := "project"
			switch reason {
			case "redaction_unavailable":
				policy.redaction = unavailable{}
			case "redaction_failed":
				policy.redaction = pinned{engine: testRedactor(t, "marker"), project: project}
			case "collector_limit":
				m.collectors.Store(maxCollectors)
			case "too_large":
				policy.MaxBytes = 1
			case "budget_exceeded":
				m.budget.windows[project] = window{start: time.Now(), bytes: projectMinuteBytes}
			case "queue_full":
				for range cap(m.queue) {
					m.queue <- queued{}
				}
			case "client_opt_out":
				policy.AllowClientOptOut = true
			}
			m.cache.Store(newSnapshot([]active{policy}, time.Now()))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if reason == "stale" {
				cancel()
			}
			if c, _ := m.Resolve(project, "", "", "", "request", reason == "client_opt_out"); c != nil {
				switch reason {
				case "empty":
				case "spoiled":
					c.CaptureDocument(map[string]json.RawMessage{"input": json.RawMessage(`[}`)})
				case "redaction_failed":
					c.CaptureDocument(map[string]json.RawMessage{"input": json.RawMessage(`[{"type":"image_url","url":"image"}]`)})
				default:
					c.CaptureDocument(map[string]json.RawMessage{"input": json.RawMessage(`"text"`)})
				}
				if c.Finish(ctx, Identity{ProjectID: project}, time.Now()) {
					t.Fatal("capture was queued")
				}
			}
			registry := prometheus.NewPedanticRegistry()
			registry.MustRegister(metric.Collector(m.Metrics))
			if problems, err := testutil.GatherAndLint(registry); err != nil || len(problems) != 0 {
				t.Fatalf("lint problems %v, error %v", problems, err)
			}
			families, err := registry.Gather()
			if err != nil {
				t.Fatal(err)
			}
			reasons := map[string]float64{}
			for _, family := range families {
				if family.GetName() == "olp_capture_dropped_by_reason_total" {
					for _, sample := range family.GetMetric() {
						reasons[sample.GetLabel()[0].GetValue()] = sample.GetCounter().GetValue()
					}
				}
			}
			if len(reasons) != len(reasonLabels) || reasons[reason] != 1 || m.dropped.Load() != 1 {
				t.Fatalf("drop reasons %v, total %d", reasons, m.dropped.Load())
			}
			var wantRedactionFailures int64
			if reason == "redaction_unavailable" || reason == "redaction_failed" {
				wantRedactionFailures = 1
			}
			if count := m.redactionFailed.Load(); count != wantRedactionFailures {
				t.Fatalf("redaction failures %d for %s", count, reason)
			}
			for label, count := range reasons {
				if label != reason && count != 0 {
					t.Fatalf("unexpected drop for %s", label)
				}
			}
		})
	}
}

func TestCaptureSaturationGauges(t *testing.T) {
	t.Parallel()
	m := NewManager(nil, nil, "", nil, nil)
	m.cache.Store(newSnapshot([]active{{
		Policy: Policy{Settings: Settings{Include: []Include{Input}, MaxBytes: maxRecord}},
		ratio:  big.NewRat(1, 1), redaction: unredacted{},
	}}, time.Now()))
	c, _ := m.Resolve("project", "", "", "", "request", false)
	if c == nil {
		t.Fatal("expected collector")
	}
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(metric.Collector(m.Metrics))
	check := func(active, queued string) {
		t.Helper()
		if err := testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP olp_capture_active_collectors Payload capture collectors currently in use.
# TYPE olp_capture_active_collectors gauge
olp_capture_active_collectors `+active+`
# HELP olp_capture_queue_depth Payload captures currently queued for delivery.
# TYPE olp_capture_queue_depth gauge
olp_capture_queue_depth `+queued+"\n"), "olp_capture_active_collectors", "olp_capture_queue_depth"); err != nil {
			t.Fatal(err)
		}
	}
	check("1", "0")
	c.CaptureDocument(map[string]json.RawMessage{"input": json.RawMessage(`"text"`)})
	if !c.Finish(t.Context(), Identity{ProjectID: "project"}, time.Now()) {
		t.Fatal("expected queued capture")
	}
	check("0", "1")
	<-m.queue
	check("0", "0")
}

func testActivePolicy(id string, settings Settings) active {
	if len(settings.Include) == 0 {
		settings.Include = []Include{Input}
	}
	if settings.MaxBytes == 0 {
		settings.MaxBytes = maxRecord
	}
	return active{
		Policy:    Policy{ID: id, Settings: settings},
		ratio:     big.NewRat(1, 1),
		redaction: unredacted{},
	}
}

func TestManagerResolvePrecedenceAndSelectors(t *testing.T) {
	t.Parallel()
	now := time.Now()
	past := now.Add(-time.Minute)

	t.Run("route-scoped policies take precedence over project wildcard and unscoped", func(t *testing.T) {
		t.Parallel()
		m := NewManager(nil, nil, "", nil, nil)
		m.cache.Store(newSnapshot([]active{
			testActivePolicy("route-only", Settings{Route: new("route-a")}),
			testActivePolicy("project-wildcard", Settings{ProjectID: new("proj-a")}),
			testActivePolicy("unscoped", Settings{}),
		}, now))

		if c, _ := m.Resolve("proj-a", "route-a", "k1", "u1", "req-1", false); c == nil || c.policyID != "route-only" {
			t.Fatalf("got %v, want route-only", c)
		}
		if c, _ := m.Resolve("proj-a", "other-route", "k1", "u1", "req-2", false); c == nil || c.policyID != "project-wildcard" {
			t.Fatalf("got %v, want project-wildcard", c)
		}
		if c, _ := m.Resolve("other-proj", "other-route", "k1", "u1", "req-3", false); c == nil || c.policyID != "unscoped" {
			t.Fatalf("got %v, want unscoped", c)
		}
	})

	t.Run("tie-breaks between project+route and route-only by SQL order", func(t *testing.T) {
		t.Parallel()
		m := NewManager(nil, nil, "", nil, nil)
		// route-only appears first in SQL order (lower p.id)
		m.cache.Store(newSnapshot([]active{
			testActivePolicy("route-only-first", Settings{Route: new("route-a")}),
			testActivePolicy("project-route-second", Settings{ProjectID: new("proj-a"), Route: new("route-a")}),
			testActivePolicy("project-wildcard", Settings{ProjectID: new("proj-a")}),
		}, now))
		if c, _ := m.Resolve("proj-a", "route-a", "", "", "req-1", false); c == nil || c.policyID != "route-only-first" {
			t.Fatalf("got %v, want route-only-first", c)
		}

		// project+route appears first in SQL order (lower p.id)
		m.cache.Store(newSnapshot([]active{
			testActivePolicy("project-route-first", Settings{ProjectID: new("proj-a"), Route: new("route-a")}),
			testActivePolicy("route-only-second", Settings{Route: new("route-a")}),
		}, now))
		if c, _ := m.Resolve("proj-a", "route-a", "", "", "req-2", false); c == nil || c.policyID != "project-route-first" {
			t.Fatalf("got %v, want project-route-first", c)
		}
	})

	t.Run("skips expired and selector-mismatched policies before tie-breaking", func(t *testing.T) {
		t.Parallel()
		m := NewManager(nil, nil, "", nil, nil)
		m.cache.Store(newSnapshot([]active{
			testActivePolicy("expired-project-route", Settings{ProjectID: new("proj-a"), Route: new("route-a"), ExpiresAt: &past}),
			testActivePolicy("mismatched-route-only", Settings{Route: new("route-a"), KeyIDs: []string{"key-other"}}),
			testActivePolicy("matching-project-route", Settings{ProjectID: new("proj-a"), Route: new("route-a"), KeyIDs: []string{"key-1", "key-2"}, EndUsers: []string{"user-1"}}),
			testActivePolicy("later-route-only", Settings{Route: new("route-a")}),
		}, now))

		if c, _ := m.Resolve("proj-a", "route-a", "key-2", "user-1", "req-1", false); c == nil || c.policyID != "matching-project-route" {
			t.Fatalf("got %v, want matching-project-route", c)
		}
		if c, _ := m.Resolve("proj-a", "route-a", "key-3", "user-1", "req-2", false); c == nil || c.policyID != "later-route-only" {
			t.Fatalf("got %v, want later-route-only", c)
		}
		if c, _ := m.Resolve("proj-a", "route-a", "key-1", "user-2", "req-3", false); c == nil || c.policyID != "later-route-only" {
			t.Fatalf("got %v, want later-route-only", c)
		}
	})

	t.Run("keySet and userSet enforce exact membership", func(t *testing.T) {
		t.Parallel()
		m := NewManager(nil, nil, "", nil, nil)
		m.cache.Store(newSnapshot([]active{
			testActivePolicy("scoped", Settings{
				ProjectID: new("proj-a"),
				KeyIDs:    []string{"key-1", "key-2"},
				EndUsers:  []string{"user-1", "user-2"},
			}),
		}, now))

		if c, _ := m.Resolve("proj-a", "any", "key-2", "user-2", "req-1", false); c == nil || c.policyID != "scoped" {
			t.Fatalf("expected match, got %v", c)
		}
		if c, _ := m.Resolve("proj-a", "any", "key-3", "user-2", "req-2", false); c != nil {
			t.Fatalf("unexpected match for unlisted key: %v", c)
		}
		if c, _ := m.Resolve("proj-a", "any", "key-1", "user-3", "req-3", false); c != nil {
			t.Fatalf("unexpected match for unlisted user: %v", c)
		}
	})

	t.Run("client opt-out respects allow_client_opt_out", func(t *testing.T) {
		t.Parallel()
		m := NewManager(nil, nil, "", nil, nil)
		m.cache.Store(newSnapshot([]active{
			testActivePolicy("allow-opt-out", Settings{Route: new("route-allow"), AllowClientOptOut: true}),
			testActivePolicy("enforced", Settings{Route: new("route-enforce"), AllowClientOptOut: false}),
		}, now))

		c, res := m.Resolve("proj-a", "route-allow", "", "", "req-1", true)
		if c != nil || res != ResolutionBypassed || !res.OptedOut() || res.HeaderValue() != "bypassed" {
			t.Fatalf("allow opt-out: got collector=%v res=%v", c, res)
		}
		if got := m.droppedByReason[dropClientOptOut].Load(); got != 1 {
			t.Fatalf("client_opt_out drops = %d, want 1", got)
		}

		c, res = m.Resolve("proj-a", "route-enforce", "", "", "req-2", true)
		if c == nil || c.policyID != "enforced" || res != ResolutionEnforced || res.OptedOut() || res.HeaderValue() != "enforced" {
			t.Fatalf("enforced opt-out: got collector=%v res=%v", c, res)
		}
		if got := m.droppedByReason[dropClientOptOut].Load(); got != 1 {
			t.Fatalf("client_opt_out drops changed on enforced policy: got %d, want 1", got)
		}

		c, res = m.Resolve("proj-a", "route-unmatched", "", "", "req-3", true)
		if c != nil || res != ResolutionNone || res.OptedOut() || res.HeaderValue() != "" {
			t.Fatalf("unmatched opt-out: got collector=%v res=%v", c, res)
		}
	})
}

func testKeywordDefinition(project, guardID, revID string, timeoutMS int64, words ...string) guardrails.Revision {
	cfg, _ := json.Marshal(map[string]any{"words": words})
	return guardrails.Revision{
		ID:            revID,
		GuardrailID:   guardID,
		ProjectID:     project,
		Type:          "builtin.keywords",
		Configuration: cfg,
		TimeoutMS:     timeoutMS,
		OnError:       guardrail.FailClosed,
	}
}

func TestManagerRedactorEngineCaching(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	project := "proj-1"
	def1 := testKeywordDefinition(project, "g-1", "rev-1", 1000, "secret-a")
	def2 := testKeywordDefinition(project, "g-2", "rev-2", 1000, "secret-b")
	defs := map[string]guardrails.Revision{def1.ID: def1, def2.ID: def2}

	makeLoaded := func(policyID string, names []string, pins []Redactor) loadedPolicy {
		return loadedPolicy{
			project: &project,
			policy: Policy{
				ID: policyID,
				Settings: Settings{
					ProjectID:   &project,
					SampleRatio: "1",
					Include:     []Include{Input},
					Redact:      names,
					MaxBytes:    maxRecord,
					Enabled:     true,
				},
				RedactorRevisions: pins,
			},
		}
	}

	pins1 := []Redactor{{Name: "kw1", GuardrailID: "g-1", RevisionID: "rev-1", Revision: 1, Type: "builtin.keywords"}}
	pins2 := []Redactor{{Name: "kw2", GuardrailID: "g-2", RevisionID: "rev-2", Revision: 1, Type: "builtin.keywords"}}

	m := NewManager(nil, nil, "", nil, nil)

	// First load compiles engine and populates cache.
	first, err := m.activate(ctx, []loadedPolicy{makeLoaded("p-1", []string{"kw1"}, pins1)}, defs, nil)
	if err != nil {
		t.Fatalf("first activate failed: %v", err)
	}
	p1, ok := first[0].redaction.(pinned)
	if !ok || p1.engine == nil {
		t.Fatalf("expected pinned engine, got %T", first[0].redaction)
	}
	if len(m.engines) != 1 {
		t.Fatalf("cached engines = %d, want 1", len(m.engines))
	}

	// Second unchanged reload reuses exact *guardrails.Engine pointer.
	second, err := m.activate(ctx, []loadedPolicy{makeLoaded("p-1", []string{"kw1"}, pins1)}, defs, nil)
	if err != nil {
		t.Fatalf("second activate failed: %v", err)
	}
	p2, ok := second[0].redaction.(pinned)
	if !ok || p2.engine != p1.engine {
		t.Fatalf("expected reused engine pointer on unchanged reload")
	}

	// Changed detector configuration recompiles and evicts stale engine.
	updatedDef1 := testKeywordDefinition(project, "g-1", "rev-1", 1000, "secret-updated")
	updatedDefs := map[string]guardrails.Revision{updatedDef1.ID: updatedDef1, def2.ID: def2}
	third, err := m.activate(ctx, []loadedPolicy{makeLoaded("p-1", []string{"kw1"}, pins1)}, updatedDefs, nil)
	if err != nil {
		t.Fatalf("third activate failed: %v", err)
	}
	p3, ok := third[0].redaction.(pinned)
	if !ok || p3.engine == nil || p3.engine == p1.engine {
		t.Fatalf("expected recompiled engine when definition configuration changed")
	}
	if len(m.engines) != 1 {
		t.Fatalf("stale engine not evicted: cached engines = %d, want 1", len(m.engines))
	}

	// Changed TimeoutMS recompiles.
	timeoutDef1 := testKeywordDefinition(project, "g-1", "rev-1", 2000, "secret-updated")
	timeoutDefs := map[string]guardrails.Revision{timeoutDef1.ID: timeoutDef1, def2.ID: def2}
	fourth, err := m.activate(ctx, []loadedPolicy{makeLoaded("p-1", []string{"kw1"}, pins1)}, timeoutDefs, nil)
	if err != nil {
		t.Fatalf("fourth activate failed: %v", err)
	}
	p4, ok := fourth[0].redaction.(pinned)
	if !ok || p4.engine == nil || p4.engine == p3.engine {
		t.Fatalf("expected recompiled engine when timeout changed")
	}

	// Definitions error fails closed with unavailable{} without reading m.engines.
	failedDefs, err := m.activate(ctx, []loadedPolicy{makeLoaded("p-1", []string{"kw1"}, pins1)}, timeoutDefs, errors.New("db error"))
	if err != nil {
		t.Fatalf("activate with definitionsErr failed: %v", err)
	}
	if _, ok := failedDefs[0].redaction.(unavailable); !ok {
		t.Fatalf("expected unavailable{} on definitionsErr, got %T", failedDefs[0].redaction)
	}
	if len(m.engines) != 0 {
		t.Fatalf("expected engines cache cleared after unavailable reload, got %d", len(m.engines))
	}

	// Warm cache again, then verify canceled context fails closed without reading m.engines.
	warmed, err := m.activate(ctx, []loadedPolicy{makeLoaded("p-2", []string{"kw2"}, pins2)}, defs, nil)
	if err != nil {
		t.Fatalf("warm activate failed: %v", err)
	}
	if _, ok := warmed[0].redaction.(pinned); !ok {
		t.Fatalf("expected pinned engine, got %T", warmed[0].redaction)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	canceledRes, err := m.activate(canceledCtx, []loadedPolicy{makeLoaded("p-2", []string{"kw2"}, pins2)}, defs, nil)
	if err != nil {
		t.Fatalf("canceled activate failed: %v", err)
	}
	if _, ok := canceledRes[0].redaction.(unavailable); !ok {
		t.Fatalf("expected unavailable{} on canceled ctx, got %T", canceledRes[0].redaction)
	}

	// Invalid binding fails closed with unavailable{}.
	badPins := []Redactor{{Name: "wrong-name", GuardrailID: "g-2", RevisionID: "rev-2", Revision: 1, Type: "builtin.keywords"}}
	invalidRes, err := m.activate(ctx, []loadedPolicy{makeLoaded("p-2", []string{"kw2"}, badPins)}, defs, nil)
	if err != nil {
		t.Fatalf("invalid binding activate failed: %v", err)
	}
	if _, ok := invalidRes[0].redaction.(unavailable); !ok {
		t.Fatalf("expected unavailable{} on invalid binding, got %T", invalidRes[0].redaction)
	}
}

func BenchmarkManagerResolveUnrelatedPolicies(b *testing.B) {
	policies := make([]active, 500)
	for i := range policies {
		policies[i] = testActivePolicy(fmt.Sprintf("policy-%03d", i), Settings{
			ProjectID: new(fmt.Sprintf("proj-%03d", i)),
			Route:     new(fmt.Sprintf("route-%03d", i)),
		})
	}
	m := NewManager(nil, nil, "", nil, nil)
	m.cache.Store(newSnapshot(policies, time.Now()))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if c, _ := m.Resolve("proj-missing", "route-missing", "key-1", "user-1", "req-1", false); c != nil {
			b.Fatal("unexpected match")
		}
	}
}

func BenchmarkManagerResolveSameProjectSelectors(b *testing.B) {
	project := "proj-shared"
	policies := make([]active, 50)
	for i := range policies {
		keys := make([]string, maxSelectors)
		users := make([]string, maxSelectors)
		for j := range maxSelectors {
			keys[j] = fmt.Sprintf("00000000-0000-4000-8000-%04d%08d", i, j)
			users[j] = fmt.Sprintf("%064x", i*maxSelectors+j)
		}
		policies[i] = testActivePolicy(fmt.Sprintf("policy-%02d", i), Settings{
			ProjectID: &project,
			KeyIDs:    keys,
			EndUsers:  users,
		})
	}
	m := NewManager(nil, nil, "", nil, nil)
	m.cache.Store(newSnapshot(policies, time.Now()))
	missingUser := strings.Repeat("f", 64)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if c, _ := m.Resolve(project, "route-1", "00000000-0000-4000-8000-999999999999", missingUser, "req-1", false); c != nil {
			b.Fatal("unexpected match")
		}
	}
}

func BenchmarkManagerReloadSteadyState(b *testing.B) {
	ctx := b.Context()
	loaded := make([]loadedPolicy, 50)
	defs := make(map[string]guardrails.Revision, 200)
	for i := range loaded {
		project := fmt.Sprintf("proj-%02d", i)
		names := make([]string, 4)
		pins := make([]Redactor, 4)
		for j := range 4 {
			name := fmt.Sprintf("det-%02d-%d", i, j)
			guardID := fmt.Sprintf("guard-%02d-%d", i, j)
			revID := fmt.Sprintf("rev-%02d-%d", i, j)
			names[j] = name
			pins[j] = Redactor{Name: name, GuardrailID: guardID, RevisionID: revID, Revision: 1, Type: "builtin.keywords"}
			defs[revID] = testKeywordDefinition(project, guardID, revID, 1000, fmt.Sprintf("word-%d-%d-a", i, j), fmt.Sprintf("word-%d-%d-b", i, j))
		}
		loaded[i] = loadedPolicy{
			project: &project,
			policy: Policy{
				ID: fmt.Sprintf("policy-%02d", i),
				Settings: Settings{
					ProjectID:   &project,
					SampleRatio: "1",
					Include:     []Include{Input},
					Redact:      names,
					MaxBytes:    maxRecord,
					Enabled:     true,
				},
				RedactorRevisions: pins,
			},
		}
	}

	m := NewManager(nil, nil, "", nil, nil)
	if _, err := m.activate(ctx, loaded, defs, nil); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := m.activate(ctx, loaded, defs, nil); err != nil {
			b.Fatal(err)
		}
	}
}
