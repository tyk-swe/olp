package publications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	publishedprompt "github.com/tyk-swe/olp/internal/gateway/prompts"
	"github.com/tyk-swe/olp/internal/routing"
)

type fakeLabelRow struct {
	label      string
	revisionID string
	weight     int
}

type fakeLabelRows struct {
	pgx.Rows
	items []fakeLabelRow
	idx   int
	err   error
}

func (r *fakeLabelRows) Close()                                       {}
func (r *fakeLabelRows) Err() error                                   { return r.err }
func (r *fakeLabelRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *fakeLabelRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeLabelRows) RawValues() [][]byte                          { return nil }
func (r *fakeLabelRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeLabelRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeLabelRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeLabelRows) Scan(dest ...any) error {
	item := r.items[r.idx-1]
	*dest[0].(*string) = item.label
	*dest[1].(*string) = item.revisionID
	*dest[2].(*int) = item.weight
	return nil
}

type fakeRevisionDetailRow struct {
	rev agent.Revision
	err error
}

func (r fakeRevisionDetailRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = r.rev.ID
	*dest[1].(*string) = r.rev.PublicationID
	*dest[2].(*string) = r.rev.ProjectID
	*dest[3].(*string) = r.rev.Kind
	*dest[4].(*string) = r.rev.Digest
	*dest[5].(*agent.Draft) = r.rev.Definition
	*dest[6].(*bool) = r.rev.Current
	*dest[7].(*[]string) = r.rev.Labels
	*dest[8].(*map[string]int) = r.rev.LabelWeights
	return nil
}

type fakeRenderQueryer struct {
	pub       *agent.Publication
	pubErr    error
	labels    []fakeLabelRow
	revisions map[string]agent.Revision
}

func (q *fakeRenderQueryer) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (q *fakeRenderQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "olp.prompt_shares") {
		return fakeBoolRow{val: false}
	}
	if strings.Contains(sql, "FROM olp.agent_publication_revisions") {
		revID := args[1].(string)
		rev, ok := q.revisions[revID]
		if !ok {
			return fakeRevisionDetailRow{err: pgx.ErrNoRows}
		}
		return fakeRevisionDetailRow{rev: rev}
	}
	return fakePublicationRow{pub: q.pub, err: q.pubErr}
}

func (q *fakeRenderQueryer) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return &fakeLabelRows{items: q.labels}, nil
}

func newRenderRequest(t *testing.T, pubID, body string) *http.Request {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(http.MethodPost, "/api/v1/prompts/"+pubID+"/render", nil)
	} else {
		req = httptest.NewRequest(http.MethodPost, "/api/v1/prompts/"+pubID+"/render", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.SetPathValue("publication_id", pubID)
	return req
}

func TestRenderPromptFormatsAndParityWithGatewayExpand(t *testing.T) {
	t.Parallel()
	projectID := ids.New()
	pubID := ids.New()
	revID := ids.New()
	actorID := ids.New()

	temp := 0.4
	topP := 0.85
	maxOut := int64(512)
	draft := agent.Draft{
		ProjectID: projectID,
		Name:      "support-prompt",
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{
				{Role: "system", Content: "You assist {{org}} customers."},
				{Role: "user", Content: "Hello {{name}}, count={{count}}."},
			},
			VariableSchema: &prompts.VariableSchema{
				Type: "object",
				Properties: map[string]prompts.VariableProperty{
					"org":   {Type: "string"},
					"name":  {Type: "string"},
					"count": {Type: "number"},
				},
				Required: []string{"org", "name"},
			},
			DefaultParameters: &prompts.Parameters{
				Temperature:     &temp,
				TopP:            &topP,
				MaxOutputTokens: &maxOut,
			},
		},
	}
	digest := agent.DraftDigest(draft)
	rev := agent.Revision{
		ID:            revID,
		PublicationID: pubID,
		ProjectID:     projectID,
		Kind:          "prompt",
		Digest:        digest,
		Definition:    draft,
		Current:       true,
		Labels:        []string{"production"},
		LabelWeights:  map[string]int{"production": 100},
	}
	q := &fakeRenderQueryer{
		pub: &agent.Publication{
			ID:         pubID,
			Kind:       "prompt",
			ProjectID:  projectID,
			Name:       "support-prompt",
			ETag:       ids.New(),
			RevisionID: &revID,
		},
		labels:    []fakeLabelRow{{label: "production", revisionID: revID, weight: 100}},
		revisions: map[string]agent.Revision{revID: rev},
	}
	viewer := authz.Principal{
		User:     authz.User{ID: actorID, Role: "viewer"},
		Projects: map[string]string{projectID: "member"},
	}

	// 1. Default format (canonical) resolving latest_revision_id when neither revision nor label supplied.
	reply, err := renderWith(newRenderRequest(t, pubID, `{"variables":{"org":"Acme","name":"Ada","count":3}}`), q, viewer, prompts.MaxTemplateBytes)
	if err != nil {
		t.Fatalf("canonical render failed: %v", err)
	}
	if reply.Status != http.StatusOK {
		t.Fatalf("got status %d, want 200", reply.Status)
	}
	raw, _ := json.Marshal(reply.Body)
	var canonical renderResponse
	if err := json.Unmarshal(raw, &canonical); err != nil {
		t.Fatalf("unmarshal canonical: %v", err)
	}
	if canonical.PublicationID != pubID || canonical.RevisionID != revID || canonical.Digest != digest || canonical.Label != "" || canonical.Format != prompts.FormatCanonical {
		t.Fatalf("unexpected canonical metadata: %+v", canonical)
	}
	if canonical.System != nil || len(canonical.Messages) != 2 || canonical.Messages[0].Content != "You assist Acme customers." || canonical.Messages[1].Content != "Hello Ada, count=3." {
		t.Fatalf("unexpected canonical messages: %+v", canonical)
	}
	if canonical.DefaultParameters == nil || *canonical.DefaultParameters.MaxOutputTokens != 512 || canonical.MaxTokens != nil {
		t.Fatalf("unexpected canonical parameters: %+v", canonical)
	}

	// Build gateway Scope to verify exact parity with inline Expand for OpenAI and Anthropic.
	routeOwner := projectID
	snap := &routing.Snapshot{
		Routes: map[string]routing.Route{
			"chat-route": {
				ID:        ids.New(),
				Slug:      "chat-route",
				ProjectID: &routeOwner,
				Fidelity:  routing.RouteFidelity{Mode: routing.FidelityTransformed},
			},
		},
		AgentPublications: []agent.Revision{rev},
	}
	scope := publishedprompt.Scope{
		Snapshot:     snap.ReadOnly(),
		MaxBodyBytes: 1 << 20,
		Admit:        func(*routing.Route) *fault.Error { return nil },
	}

	// 2. OpenAI format parity with wire.Chat Expand.
	openaiReply, err := renderWith(newRenderRequest(t, pubID, `{"label":"production","format":"openai","variables":{"org":"Acme","name":"Ada","count":3}}`), q, viewer, prompts.MaxTemplateBytes)
	if err != nil {
		t.Fatalf("openai render failed: %v", err)
	}
	var openaiResp map[string]any
	b, _ := json.Marshal(openaiReply.Body)
	if err := json.Unmarshal(b, &openaiResp); err != nil {
		t.Fatalf("unmarshal openai: %v", err)
	}
	chatBody := fmt.Sprintf(`{"model":"chat-route","olp_prompt":{"id":%q,"label":"production","variables":{"org":"Acme","name":"Ada","count":3}}}`, pubID)
	chatDoc, err := protocols.ParseSource(wire.Chat, []byte(chatBody))
	if err != nil {
		t.Fatalf("parse chat source: %v", err)
	}
	expandedChat, _, fErr := publishedprompt.Expand(scope, wire.Chat, chatDoc, "")
	if fErr != nil {
		t.Fatalf("gateway chat expand failed: %v", fErr)
	}
	var expandedChatMap map[string]any
	if err := json.Unmarshal(expandedChat.Bytes(), &expandedChatMap); err != nil {
		t.Fatalf("unmarshal expanded chat: %v", err)
	}
	if openaiResp["label"] != "production" || openaiResp["format"] != "openai" {
		t.Fatalf("unexpected openai metadata: %+v", openaiResp)
	}
	if fmt.Sprint(openaiResp["messages"]) != fmt.Sprint(expandedChatMap["messages"]) {
		t.Fatalf("openai messages mismatch:\nrender: %v\nexpand: %v", openaiResp["messages"], expandedChatMap["messages"])
	}
	if openaiResp["temperature"] != expandedChatMap["temperature"] || openaiResp["top_p"] != expandedChatMap["top_p"] || openaiResp["max_tokens"] != expandedChatMap["max_tokens"] {
		t.Fatalf("openai defaults mismatch:\nrender: %+v\nexpand: %+v", openaiResp, expandedChatMap)
	}
	if _, hasDefaultParams := openaiResp["default_parameters"]; hasDefaultParams {
		t.Fatalf("openai response should not include default_parameters: %+v", openaiResp)
	}

	// 3. Anthropic format parity with wire.Anthropic Expand.
	anthropicReply, err := renderWith(newRenderRequest(t, pubID, fmt.Sprintf(`{"revision":%q,"format":"anthropic","variables":{"org":"Acme","name":"Ada","count":3}}`, revID)), q, viewer, prompts.MaxTemplateBytes)
	if err != nil {
		t.Fatalf("anthropic render failed: %v", err)
	}
	var anthropicResp map[string]any
	b, _ = json.Marshal(anthropicReply.Body)
	if err := json.Unmarshal(b, &anthropicResp); err != nil {
		t.Fatalf("unmarshal anthropic: %v", err)
	}
	anthBody := fmt.Sprintf(`{"model":"chat-route","olp_prompt":{"id":%q,"revision_id":%q,"variables":{"org":"Acme","name":"Ada","count":3}}}`, pubID, revID)
	anthDoc, err := protocols.ParseSource(wire.Anthropic, []byte(anthBody))
	if err != nil {
		t.Fatalf("parse anthropic source: %v", err)
	}
	expandedAnth, _, fErr := publishedprompt.Expand(scope, wire.Anthropic, anthDoc, "")
	if fErr != nil {
		t.Fatalf("gateway anthropic expand failed: %v", fErr)
	}
	var expandedAnthMap map[string]any
	if err := json.Unmarshal(expandedAnth.Bytes(), &expandedAnthMap); err != nil {
		t.Fatalf("unmarshal expanded anthropic: %v", err)
	}
	if anthropicResp["system"] != expandedAnthMap["system"] {
		t.Fatalf("anthropic system mismatch: render=%v expand=%v", anthropicResp["system"], expandedAnthMap["system"])
	}
	if fmt.Sprint(anthropicResp["messages"]) != fmt.Sprint(expandedAnthMap["messages"]) {
		t.Fatalf("anthropic messages mismatch:\nrender: %v\nexpand: %v", anthropicResp["messages"], expandedAnthMap["messages"])
	}
	if anthropicResp["max_tokens"] != expandedAnthMap["max_tokens"] || anthropicResp["temperature"] != expandedAnthMap["temperature"] || anthropicResp["top_p"] != expandedAnthMap["top_p"] {
		t.Fatalf("anthropic defaults mismatch:\nrender: %+v\nexpand: %+v", anthropicResp, expandedAnthMap)
	}
}

func TestRenderPromptWeightedLabelMatchesGatewaySelection(t *testing.T) {
	t.Parallel()
	projectID := ids.New()
	pubID := ids.New()
	revA := ids.New()
	revB := ids.New()
	actorID := ids.New()

	mkRev := func(revID, prefix string) agent.Revision {
		draft := agent.Draft{
			ProjectID: projectID,
			Name:      "split-prompt",
			Prompt: &prompts.Definition{
				Messages:       []prompts.Message{{Role: "user", Content: prefix + ": {{name}}"}},
				VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}}, Required: []string{"name"}},
			},
		}
		return agent.Revision{
			ID: revID, PublicationID: pubID, ProjectID: projectID, Kind: "prompt",
			Digest: agent.DraftDigest(draft), Definition: draft,
			Labels: []string{"production"}, LabelWeights: map[string]int{"production": 50},
		}
	}

	rA := mkRev(revA, "Variant A")
	rB := mkRev(revB, "Variant B")
	q := &fakeRenderQueryer{
		pub: &agent.Publication{ID: pubID, Kind: "prompt", ProjectID: projectID, Name: "split-prompt", ETag: ids.New(), RevisionID: &revA},
		labels: []fakeLabelRow{
			{label: "production", revisionID: revA, weight: 50},
			{label: "production", revisionID: revB, weight: 50},
		},
		revisions: map[string]agent.Revision{revA: rA, revB: rB},
	}
	snap := &routing.Snapshot{
		AgentPublications: []agent.Revision{rA, rB},
	}
	view := snap.ReadOnly()
	viewer := authz.Principal{User: authz.User{ID: actorID, Role: "viewer"}, Projects: map[string]string{projectID: "member"}}

	seen := map[string]int{}
	for i := range 30 {
		affinity := fmt.Sprintf("user-%d", i)
		gwRev, ok := view.SelectPromptPublication(projectID, pubID, "", "production", []byte(affinity))
		if !ok {
			t.Fatalf("gateway SelectPromptPublication returned false for %s", affinity)
		}
		body := fmt.Sprintf(`{"label":"production","affinity_key":%q,"variables":{"name":"Ada"}}`, affinity)
		reply, err := renderWith(newRenderRequest(t, pubID, body), q, viewer, prompts.MaxTemplateBytes)
		if err != nil {
			t.Fatalf("renderWith failed for %s: %v", affinity, err)
		}
		resp := reply.Body.(renderResponse)
		if resp.RevisionID != gwRev.ID {
			t.Fatalf("affinity %q: render selected %s, gateway selected %s", affinity, resp.RevisionID, gwRev.ID)
		}
		if resp.Label != "production" {
			t.Fatalf("expected label=production, got %q", resp.Label)
		}
		seen[resp.RevisionID]++
	}
	if seen[revA] == 0 || seen[revB] == 0 {
		t.Fatalf("expected both weighted revisions to be selected across affinity keys, got %v", seen)
	}

	unkeyed := map[string]int{}
	for range 64 {
		reply, err := renderWith(newRenderRequest(t, pubID, `{"label":"production","variables":{"name":"Ada"}}`), q, viewer, prompts.MaxTemplateBytes)
		if err != nil {
			t.Fatalf("renderWith without affinity_key failed: %v", err)
		}
		unkeyed[reply.Body.(renderResponse).RevisionID]++
	}
	if unkeyed[revA] == 0 || unkeyed[revB] == 0 {
		t.Fatalf("expected calls without affinity_key to follow the split, got %v", unkeyed)
	}
}

func TestRenderPromptErrorCases(t *testing.T) {
	t.Parallel()
	projectID := ids.New()
	otherProjectID := ids.New()
	pubID := ids.New()
	revID := ids.New()
	actorID := ids.New()

	draft := agent.Draft{
		ProjectID: projectID,
		Name:      "guarded-prompt",
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{{Role: "user", Content: "Hello {{name}}!"}},
			VariableSchema: &prompts.VariableSchema{
				Type:       "object",
				Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}},
				Required:   []string{"name"},
			},
		},
	}
	rev := agent.Revision{
		ID: revID, PublicationID: pubID, ProjectID: projectID, Kind: "prompt",
		Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
	}
	q := &fakeRenderQueryer{
		pub:       &agent.Publication{ID: pubID, Kind: "prompt", ProjectID: projectID, Name: "guarded-prompt", ETag: ids.New(), RevisionID: &revID},
		revisions: map[string]agent.Revision{revID: rev},
	}
	viewer := authz.Principal{User: authz.User{ID: actorID, Role: "viewer"}, Projects: map[string]string{projectID: "member"}}
	outsider := authz.Principal{User: authz.User{ID: actorID, Role: "viewer"}, Projects: map[string]string{otherProjectID: "member"}}

	assertProblemStatus := func(t *testing.T, err error, wantStatuses ...int) {
		t.Helper()
		if err == nil {
			t.Fatalf("expected error with status %v, got nil", wantStatuses)
		}
		var prob *problem.Problem
		if !errors.As(err, &prob) {
			t.Fatalf("expected *problem.Problem, got %T: %v", err, err)
		}
		if slices.Contains(wantStatuses, prob.Status) {
			return
		}
		t.Fatalf("got status %d (%s: %s), want one of %v", prob.Status, prob.Code, prob.Detail, wantStatuses)
	}

	t.Run("both revision and label returns 400", func(t *testing.T) {
		_, err := renderWith(newRenderRequest(t, pubID, fmt.Sprintf(`{"revision":%q,"label":"production"}`, revID)), q, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusBadRequest)
	})

	t.Run("empty body is accepted and validated as no variables", func(t *testing.T) {
		req := newRenderRequest(t, pubID, "")
		req.Body = http.MaxBytesReader(nil, req.Body, 1<<20) // as the management guard does
		_, err := renderWith(req, q, viewer, prompts.MaxTemplateBytes)
		var prob *problem.Problem
		if !errors.As(err, &prob) || prob.Code != "invalid_prompt" {
			t.Fatalf("expected invalid_prompt for the missing variable, got %v", err)
		}
	})

	t.Run("unknown format returns 400", func(t *testing.T) {
		_, err := renderWith(newRenderRequest(t, pubID, `{"format":"bedrock","variables":{"name":"Ada"}}`), q, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusBadRequest)
	})

	t.Run("missing required variable returns 400", func(t *testing.T) {
		_, err := renderWith(newRenderRequest(t, pubID, `{"variables":{}}`), q, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusBadRequest)
		var prob *problem.Problem
		if errors.As(err, &prob) && !strings.Contains(prob.Detail, "name") {
			t.Fatalf("expected error detail to mention missing variable name, got %q", prob.Detail)
		}
	})

	t.Run("object or array variable returns 400", func(t *testing.T) {
		_, err := renderWith(newRenderRequest(t, pubID, `{"variables":{"name":{"nested":true}}}`), q, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusBadRequest)
		_, err = renderWith(newRenderRequest(t, pubID, `{"variables":{"name":["a","b"]}}`), q, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusBadRequest)
	})

	t.Run("render too large returns 413", func(t *testing.T) {
		_, err := renderWith(newRenderRequest(t, pubID, `{"variables":{"name":"This is definitely longer than ten bytes"}}`), q, viewer, 10)
		assertProblemStatus(t, err, http.StatusRequestEntityTooLarge)
	})

	t.Run("unauthorized project returns 403 or 404", func(t *testing.T) {
		_, err := renderWith(newRenderRequest(t, pubID, `{"variables":{"name":"Ada"}}`), q, outsider, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusForbidden, http.StatusNotFound)
	})

	t.Run("unpublished prompt returns 404", func(t *testing.T) {
		unpubQ := &fakeRenderQueryer{
			pub: &agent.Publication{ID: pubID, Kind: "prompt", ProjectID: projectID, Name: "unpublished", ETag: ids.New(), RevisionID: nil},
		}
		_, err := renderWith(newRenderRequest(t, pubID, `{"variables":{"name":"Ada"}}`), unpubQ, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusNotFound)
	})

	t.Run("unassigned label returns 404", func(t *testing.T) {
		_, err := renderWith(newRenderRequest(t, pubID, `{"label":"staging","variables":{"name":"Ada"}}`), q, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusNotFound)
	})

	t.Run("retired prompt returns 409", func(t *testing.T) {
		retiredQ := &fakeRenderQueryer{
			pub: &agent.Publication{ID: pubID, Kind: "prompt", ProjectID: projectID, Name: "retired", ETag: ids.New(), RevisionID: &revID, Retired: true},
		}
		_, err := renderWith(newRenderRequest(t, pubID, `{"variables":{"name":"Ada"}}`), retiredQ, viewer, prompts.MaxTemplateBytes)
		assertProblemStatus(t, err, http.StatusConflict)
	})
}
