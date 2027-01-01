package publications

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type fakeRevisionRows struct {
	pgx.Rows
	items []RevisionSummary
	idx   int
	err   error
}

func (r *fakeRevisionRows) Close()                        {}
func (r *fakeRevisionRows) Err() error                    { return r.err }
func (r *fakeRevisionRows) CommandTag() pgconn.CommandTag { return pgconn.NewCommandTag("SELECT") }
func (r *fakeRevisionRows) FieldDescriptions() []pgconn.FieldDescription {
	return nil
}
func (r *fakeRevisionRows) RawValues() [][]byte { return nil }
func (r *fakeRevisionRows) Conn() *pgx.Conn     { return nil }
func (r *fakeRevisionRows) Values() ([]any, error) {
	return nil, nil
}
func (r *fakeRevisionRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRevisionRows) Scan(dest ...any) error {
	item := r.items[r.idx-1]
	*dest[0].(*string) = item.ID
	*dest[1].(*string) = item.PublicationID
	*dest[2].(*string) = item.Digest
	*dest[3].(*string) = item.CreatedBy
	*dest[4].(*time.Time) = item.CreatedAt
	*dest[5].(*bool) = item.Current
	*dest[6].(*[]string) = item.Labels
	*dest[7].(*map[string]int) = item.LabelWeights
	return nil
}

type fakePublicationRow struct {
	pub *agent.Publication
	err error
}

func (r fakePublicationRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = r.pub.ID
	*dest[1].(*string) = r.pub.Kind
	*dest[2].(*string) = r.pub.ProjectID
	*dest[3].(*string) = r.pub.Name
	*dest[4].(*string) = r.pub.ETag
	*dest[5].(*agent.Draft) = r.pub.Draft
	*dest[6].(**string) = r.pub.RevisionID
	*dest[7].(*bool) = r.pub.Retired
	if len(dest) > 8 {
		*dest[8].(**string) = r.pub.CollectionID
	}
	if len(dest) > 9 {
		*dest[9].(**string) = r.pub.SourcePublicationID
	}
	if len(dest) > 10 {
		*dest[10].(**string) = r.pub.SourceRevisionID
	}
	return nil
}

type fakeBoolRow struct {
	val bool
	err error
}

func (r fakeBoolRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*bool) = r.val
	return nil
}

type fakeQueryer struct {
	pub        *agent.Publication
	pubErr     error
	shared     bool
	revisions  []RevisionSummary
	lastArgs   []any
	queryCalls int
}

func (q *fakeQueryer) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (q *fakeQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "olp.prompt_shares") {
		return fakeBoolRow{val: q.shared}
	}
	return fakePublicationRow{pub: q.pub, err: q.pubErr}
}

func (q *fakeQueryer) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	q.queryCalls++
	q.lastArgs = args
	return &fakeRevisionRows{items: q.revisions}, nil
}

func TestListRevisionsReturnsNewestFirstAndCursor(t *testing.T) {
	pubID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	projectID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
	actorID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603"
	rev2 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50620"
	rev1 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50610"
	rev0 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50605"
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)

	q := &fakeQueryer{
		pub: &agent.Publication{
			ID:         pubID,
			Kind:       "prompt",
			ProjectID:  projectID,
			Name:       "support-prompt",
			ETag:       "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50699",
			RevisionID: &rev2,
		},
		revisions: []RevisionSummary{
			{ID: rev2, PublicationID: pubID, Digest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", CreatedBy: actorID, CreatedAt: now, Current: true, Labels: []string{"staging"}, LabelWeights: map[string]int{"staging": 90}},
			{ID: rev1, PublicationID: pubID, Digest: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", CreatedBy: actorID, CreatedAt: now.Add(-time.Hour), Current: false, Labels: []string{"production"}},
			{ID: rev0, PublicationID: pubID, Digest: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", CreatedBy: actorID, CreatedAt: now.Add(-2 * time.Hour), Current: false, Labels: nil},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/prompts/"+pubID+"/revisions?limit=2", nil)
	req.SetPathValue("publication_id", pubID)
	principal := authz.Principal{
		User:     authz.User{ID: actorID, Role: "viewer"},
		Projects: map[string]string{projectID: "member"},
	}

	reply, err := listRevisionsWith(req, q, principal, "prompt")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if q.queryCalls != 1 {
		t.Fatalf("expected 1 query call, got %d", q.queryCalls)
	}
	if gotLimit := q.lastArgs[2].(int); gotLimit != 3 {
		t.Fatalf("expected SQL limit 3 (page.Limit+1), got %d", gotLimit)
	}

	raw, err := json.Marshal(reply.Body)
	if err != nil {
		t.Fatalf("marshal reply body: %v", err)
	}
	var payload struct {
		Items      []RevisionSummary `json:"items"`
		NextCursor *string           `json:"next_cursor"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal reply body: %v", err)
	}
	if len(payload.Items) != 2 {
		t.Fatalf("expected 2 items on page, got %d", len(payload.Items))
	}
	if payload.Items[0].ID != rev2 || !payload.Items[0].Current || len(payload.Items[0].Labels) != 1 || payload.Items[0].Labels[0] != "staging" || payload.Items[0].LabelWeights["staging"] != 90 {
		t.Fatalf("unexpected first revision: %+v", payload.Items[0])
	}
	if payload.Items[1].ID != rev1 || payload.Items[1].Current || len(payload.Items[1].Labels) != 1 || payload.Items[1].Labels[0] != "production" {
		t.Fatalf("unexpected second revision: %+v", payload.Items[1])
	}
	if payload.NextCursor == nil || *payload.NextCursor == "" {
		t.Fatalf("expected non-empty next_cursor, got %v", payload.NextCursor)
	}

	nextReq := httptest.NewRequest(http.MethodGet, "/api/v1/prompts/"+pubID+"/revisions?limit=2&cursor="+*payload.NextCursor, nil)
	nextReq.SetPathValue("publication_id", pubID)
	q.revisions = q.revisions[2:]
	if _, err := listRevisionsWith(nextReq, q, principal, "prompt"); err != nil {
		t.Fatalf("unexpected error on second page: %v", err)
	}
	if gotBefore := q.lastArgs[1].(string); gotBefore != rev1 {
		t.Fatalf("expected cursor to decode to %q, got %q", rev1, gotBefore)
	}
}

func TestListRevisionsRejectsUnauthorizedCaller(t *testing.T) {
	pubID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	projectID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
	otherProjectID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50699"

	q := &fakeQueryer{
		pub: &agent.Publication{
			ID:        pubID,
			Kind:      "prompt",
			ProjectID: projectID,
			Name:      "support-prompt",
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/prompts/"+pubID+"/revisions", nil)
	req.SetPathValue("publication_id", pubID)
	outsider := authz.Principal{
		User:     authz.User{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603", Role: "viewer"},
		Projects: map[string]string{otherProjectID: "member"},
	}

	_, err := listRevisionsWith(req, q, outsider, "prompt")
	if err == nil {
		t.Fatal("expected error for unauthorized caller")
	}
	var prob *problem.Problem
	if !errors.As(err, &prob) {
		t.Fatalf("expected problem error, got %T: %v", err, err)
	}
	if prob.Status != http.StatusNotFound && prob.Status != http.StatusForbidden {
		t.Fatalf("expected 403 or 404, got %d", prob.Status)
	}
	if q.queryCalls != 0 {
		t.Fatalf("expected 0 revision queries for unauthorized caller, got %d", q.queryCalls)
	}
}

func TestListRevisionsNormalizesEmptyLabelsAndSupportsAllKinds(t *testing.T) {
	pubID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	projectID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
	revID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50610"
	actorID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603"

	for _, kind := range []string{"prompt", "toolset", "agent"} {
		q := &fakeQueryer{
			pub: &agent.Publication{ID: pubID, Kind: kind, ProjectID: projectID, Name: "test-" + kind},
			revisions: []RevisionSummary{
				{ID: revID, PublicationID: pubID, Digest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", CreatedBy: actorID, CreatedAt: time.Now().UTC(), Current: true, Labels: nil},
			},
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/"+kind+"s/"+pubID+"/revisions", nil)
		req.SetPathValue("publication_id", pubID)
		principal := authz.Principal{User: authz.User{ID: actorID, Role: "owner"}, AllProjects: true}

		reply, err := listRevisionsWith(req, q, principal, kind)
		if err != nil {
			t.Fatalf("kind %s: unexpected error: %v", kind, err)
		}
		raw, err := json.Marshal(reply.Body)
		if err != nil {
			t.Fatalf("kind %s: marshal: %v", kind, err)
		}
		var payload struct {
			Items []RevisionSummary `json:"items"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("kind %s: unmarshal: %v", kind, err)
		}
		if len(payload.Items) != 1 || payload.Items[0].Labels == nil || len(payload.Items[0].Labels) != 0 {
			t.Fatalf("kind %s: expected empty non-nil labels slice, got %+v", kind, payload.Items)
		}
	}
}
