package batches

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/usage"
)

func TestCloseDecision(t *testing.T) {
	t.Parallel()

	deadline := time.Unix(100, 0)
	counts := ResultCounts{
		ResultSucceeded: 2,
		ResultExpired:   1,
		ResultCancelled: 1,
		ResultErrored:   1,
		ResultAggregate: 1,
		ResultGap:       4,
	}
	if counts.Observed() != 6 || Gap(nil, counts) != 1 || Gap(new(int64(5)), counts) != 1 || Gap(new(int64(9)), counts) != 3 {
		t.Fatal("gaps must not count as observed results")
	}
	for _, tc := range []struct {
		expected                    *int64
		conflict, terminal, expired bool
		want                        Decision
	}{
		{nil, false, false, false, Decision{State: StateActive}},
		{nil, false, true, false, Decision{StateUncertain, 1}},
		{new(int64(9)), false, false, false, Decision{State: StateActive}},
		{new(int64(9)), true, true, true, Decision{StateUncertain, 3}},
		{new(int64(6)), false, false, false, Decision{State: StateSettled}},
		{new(int64(5)), false, true, true, Decision{State: StateSettled}},
		{new(int64(9)), false, true, false, Decision{StateUncertain, 3}},
		{new(int64(9)), false, false, true, Decision{StateUncertain, 3}},
		{new(int64(6)), true, true, false, Decision{State: StateConflict}},
		{new(int64(6)), true, true, true, Decision{StateUncertain, 1}},
	} {
		now := deadline.Add(-1)
		if tc.expired {
			now = deadline
		}
		if got := CloseDecision(tc.expected, counts, tc.conflict, tc.terminal, now, deadline); got != tc.want {
			t.Errorf("%+v got %+v", tc, got)
		}
	}
	for terminal, want := range map[bool]State{false: StateActive, true: StateSettled} {
		if got := CloseDecision(new(int64), nil, false, terminal, deadline.Add(-1), deadline); got.State != want {
			t.Errorf("empty batch terminal=%v: %+v", terminal, got)
		}
	}
}

func TestSubmissionRecovery(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in     Submission
		source string
	}{
		{FilesSubmission{"input", "local", "/generate", "24h", json.RawMessage(`{"key":1}`)}, "input"},
		{GeminiManagedSubmission{"files/a", "local", "/generate", json.RawMessage(`{"key":2}`)}, "files/a"},
		{GeminiFileSubmission{"files/b", "local"}, "files/b"},
		{GeminiInlineSubmission{}, ""}, {VertexSubmission{"label"}, ""},
		{BedrockSubmission{"token", json.RawMessage(`{"job":1}`)}, ""}, {AnthropicSubmission{}, ""},
	} {
		raw, err := encodeSubmission(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodeSubmission(raw)
		if err != nil || !reflect.DeepEqual(got, tc.in) || got.Source() != tc.source {
			t.Errorf("%s recovered as %+v: %v", raw, got, err)
		}
	}
	if got, err := decodeSubmission(nil); got != nil || err != nil {
		t.Errorf("absent submission: %v %v", got, err)
	}
	for _, raw := range []string{"{", `{"type":"other"}`, `{"type":"files"}`, `{"type":"vertex","identity":{"vertex_label":1}}`} {
		if _, err := decodeSubmission([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func settlementTemplate(now time.Time) *usage.Event {
	provider := uuid.NewString()
	return &usage.Event{
		RuntimeGenerationID: uuid.NewString(), APIKeyID: uuid.NewString(),
		ProviderID: &provider, UpstreamModel: new("model"), RouteSlug: "primary",
		Operation: "generation", Surface: "openai",
		Attempts: []usage.Attempt{{
			Ordinal: 1, ProviderID: provider, UpstreamModel: "model", StartedAt: now.Add(-time.Second),
		}},
	}
}

func TestResultEventReplayAndPricing(t *testing.T) {
	t.Parallel()

	now := time.Unix(100, 0).UTC()
	id := uuid.New()
	template := settlementTemplate(now)
	u := usage.AttemptUsage{
		Evidence:        usage.EvidenceFrom(true, true, false),
		UsageQuantities: usage.UsageQuantities{InputTokens: new(int64(7))},
	}
	event := func(resource uuid.UUID, digest string, kind ResultKind, at time.Time) *usage.Event {
		t.Helper()
		e, err := ResultEvent(template, resource, []byte(digest), Result{Kind: kind, Usage: u}, at)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	first := event(id, "a", ResultSucceeded, now)
	replay := event(id, "a", ResultSucceeded, now.Add(time.Hour))
	if first.EventID != first.RequestID || first.EventID != replay.EventID ||
		first.Attempts[0].ID != replay.Attempts[0].ID || first.EventID == first.Attempts[0].ID ||
		uuid.MustParse(first.EventID).Version() != 5 || uuid.MustParse(first.Attempts[0].ID).Version() != 5 {
		t.Fatal("unstable event or attempt identity")
	}
	if !first.Batch || !first.Committed || !first.UsageComplete || *first.InputTokens != 7 ||
		*first.StatusCode != 200 || template.Attempts[0].Committed || template.EventID != "" {
		t.Fatal("incorrect settlement or template changed")
	}
	failed := event(id, "a", ResultErrored, now)
	if failed.StatusCode != nil || failed.ErrorClass == nil || *failed.ErrorClass != "batch_errored" {
		t.Errorf("failure %+v", failed)
	}
	for _, other := range []*usage.Event{failed, event(id, "b", ResultSucceeded, now), event(uuid.New(), "a", ResultSucceeded, now)} {
		if first.EventID == other.EventID || first.Attempts[0].ID == other.Attempts[0].ID {
			t.Error("distinct results collided")
		}
	}
	for policy, complete := range map[string]bool{
		"":   false,
		"{}": false,
		`{"batch_aggregate_pricing_uncertain":true}`:  false,
		`{"batch_aggregate_pricing_uncertain":false}`: true,
	} {
		if policy != "" {
			template.Attempts[0].Routing = &usage.Routing{Policy: new(json.RawMessage(policy))}
		} else {
			template.Attempts[0].Routing = nil
		}
		got := event(id, "a", ResultAggregate, now)
		if got.UsageComplete != complete || !got.Attempts[0].Usage.Batch || *got.InputTokens != 7 ||
			!complete && got.Attempts[0].Usage.Evidence != usage.EvidenceObservedIncompleteUncertain {
			t.Errorf("policy %q: %+v", policy, got.Attempts[0].Usage)
		}
	}
	template.Attempts[0].Routing = &usage.Routing{Policy: new(json.RawMessage(`{"batch_aggregate_pricing_uncertain":"no"}`))}
	if _, err := ResultEvent(template, id, []byte("a"), Result{Kind: ResultAggregate, Usage: u}, now); err == nil {
		t.Fatal("accepted malformed provenance")
	}
}

func TestResultEventRequiresUniqueIdentity(t *testing.T) {
	t.Parallel()

	now := time.Unix(100, 0)
	id := uuid.New()
	digest := []byte("key")
	template := settlementTemplate(now)
	missing, multiple := *template, *template
	missing.Attempts = nil
	multiple.Attempts = []usage.Attempt{template.Attempts[0], template.Attempts[0]}
	result := Result{Kind: ResultCancelled, Usage: usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete}}
	if _, err := ResultEvent(template, id, digest, result, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		template *usage.Event
		resource uuid.UUID
		digest   []byte
		kind     ResultKind
	}{
		{nil, id, digest, result.Kind},
		{&missing, id, digest, result.Kind},
		{&multiple, id, digest, result.Kind},
		{template, uuid.Nil, digest, result.Kind}, {template, id, nil, result.Kind}, {template, id, digest, "unknown"},
	} {
		invalid := result
		invalid.Kind = tc.kind
		if got, err := ResultEvent(tc.template, tc.resource, tc.digest, invalid, now); err == nil || got != nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}
