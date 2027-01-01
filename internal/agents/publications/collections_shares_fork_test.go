package publications

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func strPtr(s string) *string { return &s }

func TestValidateCollectionHierarchy(t *testing.T) {
	c1 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50001"
	c2 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50002"
	c3 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50003"
	c4 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50004"
	other := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50099"

	tree := map[string]*string{
		c1: nil,
		c2: strPtr(c1),
		c3: strPtr(c2),
		c4: nil,
	}

	// Creating root collection is valid.
	if err := ValidateCollectionHierarchy(tree, "", nil); err != nil {
		t.Fatalf("expected root creation to succeed, got %v", err)
	}
	// Creating level 2 under c1 is valid.
	if err := ValidateCollectionHierarchy(tree, "", strPtr(c1)); err != nil {
		t.Fatalf("expected depth-2 creation to succeed, got %v", err)
	}
	// Creating level 3 under c2 is valid.
	if err := ValidateCollectionHierarchy(tree, "", strPtr(c2)); err != nil {
		t.Fatalf("expected depth-3 creation to succeed, got %v", err)
	}
	// Creating level 4 under c3 is rejected.
	if err := ValidateCollectionHierarchy(tree, "", strPtr(c3)); err == nil {
		t.Fatal("expected depth-4 creation to fail")
	}
	// Parent outside project is rejected.
	if err := ValidateCollectionHierarchy(tree, "", strPtr(other)); err == nil {
		t.Fatal("expected missing parent to fail")
	}
	// Self-parenting is rejected.
	if err := ValidateCollectionHierarchy(tree, c1, strPtr(c1)); err == nil {
		t.Fatal("expected self-parent to fail")
	}
	// Direct cycle (c1 -> c2) is rejected.
	if err := ValidateCollectionHierarchy(tree, c1, strPtr(c2)); err == nil {
		t.Fatal("expected direct cycle to fail")
	}
	// Indirect cycle (c1 -> c3) is rejected.
	if err := ValidateCollectionHierarchy(tree, c1, strPtr(c3)); err == nil {
		t.Fatal("expected indirect cycle to fail")
	}
	// Moving a depth-2 subtree (c2 -> c3) under c4 (depth 1) makes depth 3 -> valid.
	if err := ValidateCollectionHierarchy(tree, c2, strPtr(c4)); err != nil {
		t.Fatalf("expected moving depth-2 subtree under root to succeed, got %v", err)
	}
	// Moving a depth-3 subtree (c1 -> c2 -> c3) under c4 (depth 1) makes depth 4 -> rejected.
	if err := ValidateCollectionHierarchy(tree, c1, strPtr(c4)); err == nil {
		t.Fatal("expected moving depth-3 subtree under root to fail (depth 4)")
	}
}

func TestNormalizeRequests(t *testing.T) {
	projID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50101"
	orgID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50102"

	if _, err := normalizeShareRequest(shareRequest{}); err == nil {
		t.Fatal("expected empty share request to fail")
	}
	if _, err := normalizeShareRequest(shareRequest{TargetProjectID: strPtr(projID), TargetOrganizationID: strPtr(orgID)}); err == nil {
		t.Fatal("expected share request with both targets to fail")
	}
	if _, err := normalizeShareRequest(shareRequest{TargetProjectID: strPtr("not-a-uuid")}); err == nil {
		t.Fatal("expected invalid project UUID to fail")
	}
	if got, err := normalizeShareRequest(shareRequest{TargetProjectID: strPtr(projID)}); err != nil || got.TargetProjectID == nil || *got.TargetProjectID != projID {
		t.Fatalf("expected valid project share request, got %+v, err=%v", got, err)
	}
	if got, err := normalizeShareRequest(shareRequest{TargetOrganizationID: strPtr(orgID)}); err != nil || got.TargetOrganizationID == nil || *got.TargetOrganizationID != orgID {
		t.Fatalf("expected valid org share request, got %+v, err=%v", got, err)
	}

	if _, err := normalizeForkRequest(forkRequest{}); err == nil {
		t.Fatal("expected fork without project_id to fail")
	}
	if got, err := normalizeForkRequest(forkRequest{ProjectID: projID, Name: "  My Fork  "}); err != nil || got.Name != "My Fork" {
		t.Fatalf("expected valid fork request, got %+v, err=%v", got, err)
	}
}

func TestOptionalCollectionIDUnmarshal(t *testing.T) {
	var omitted draftRequest
	if err := json.Unmarshal([]byte(`{"project_id":"0192cf87-d4ab-7f2e-a8b1-c2d3e4f50101","name":"a"}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if omitted.CollectionID.Present {
		t.Fatal("expected omitted collection_id to have Present=false")
	}

	var cleared draftRequest
	if err := json.Unmarshal([]byte(`{"project_id":"0192cf87-d4ab-7f2e-a8b1-c2d3e4f50101","name":"a","collection_id":null}`), &cleared); err != nil {
		t.Fatal(err)
	}
	if !cleared.CollectionID.Present || cleared.CollectionID.Value != nil {
		t.Fatalf("expected null collection_id to clear, got %+v", cleared.CollectionID)
	}

	colID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50201"
	var assigned draftRequest
	if err := json.Unmarshal([]byte(`{"project_id":"0192cf87-d4ab-7f2e-a8b1-c2d3e4f50101","name":"a","collection_id":"`+colID+`"}`), &assigned); err != nil {
		t.Fatal(err)
	}
	if !assigned.CollectionID.Present || assigned.CollectionID.Value == nil || *assigned.CollectionID.Value != colID {
		t.Fatalf("expected assigned collection_id %s, got %+v", colID, assigned.CollectionID)
	}
}

func TestSharedPromptVisibilityAndMutationGuard(t *testing.T) {
	pubID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	ownerProj := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
	recipientProj := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603"
	actorID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50604"
	revID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50620"

	basePub := &agent.Publication{
		ID:         pubID,
		Kind:       "prompt",
		ProjectID:  ownerProj,
		Name:       "shared-prompt",
		ETag:       "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50699",
		RevisionID: &revID,
	}

	recipient := authz.Principal{
		User:     authz.User{ID: actorID, Role: "viewer"},
		Projects: map[string]string{recipientProj: "manager"},
	}

	// Shared prompt is visible to recipient and marked Shared=true.
	qShared := &fakeQueryer{
		pub:    basePub,
		shared: true,
		revisions: []RevisionSummary{
			{ID: revID, PublicationID: pubID, Digest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", CreatedBy: actorID, CreatedAt: time.Now().UTC(), Current: true, Labels: []string{"production"}},
		},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/prompts/"+pubID+"/revisions", nil)
	req.SetPathValue("publication_id", pubID)

	visiblePub, err := visibleWith(req, qShared, recipient, "prompt")
	if err != nil {
		t.Fatalf("expected shared prompt to be visible, got %v", err)
	}
	if !visiblePub.Shared {
		t.Fatal("expected visiblePub.Shared to be true for share recipient")
	}

	reply, err := listRevisionsWith(req, qShared, recipient, "prompt")
	if err != nil {
		t.Fatalf("expected recipient to list revisions of shared prompt, got %v", err)
	}
	if reply.Status != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", reply.Status)
	}

	// Share recipient attempting owner-manager operation gets 403 Forbidden.
	_, err = requirePromptOwnerManager(t.Context(), qShared, recipient, pubID, false)
	var prob *problem.Problem
	if !errors.As(err, &prob) || prob.Status != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for share recipient mutation, got %v", err)
	}

	// Unshared prompt returns 404 NotFound (no enumeration).
	qUnshared := &fakeQueryer{pub: basePub, shared: false}
	_, err = visibleWith(req, qUnshared, recipient, "prompt")
	if !errors.As(err, &prob) || prob.Status != http.StatusNotFound {
		t.Fatalf("expected 404 NotFound for unshared prompt, got %v", err)
	}
	_, err = requirePromptOwnerManager(t.Context(), qUnshared, recipient, pubID, false)
	if !errors.As(err, &prob) || prob.Status != http.StatusNotFound {
		t.Fatalf("expected 404 NotFound for unshared prompt manager check, got %v", err)
	}
}
