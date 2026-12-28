package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/usage/savedviews"
)

func TestSavedViewAuthorizationRules(t *testing.T) {
	projA := "11111111-1111-7111-8111-111111111111"
	projB := "22222222-2222-7222-8222-222222222222"
	userA := "aaaaaaaa-aaaa-7aaa-8aaa-aaaaaaaaaaaa"
	userB := "bbbbbbbb-bbbb-7bbb-8bbb-bbbbbbbbbbbb"

	globalOperator := authz.Principal{
		User:        authz.User{ID: userA, Role: authz.RoleOperator, AccessScope: "global"},
		Kind:        "user",
		AllProjects: true,
	}
	globalViewer := authz.Principal{
		User:        authz.User{ID: userB, Role: authz.RoleViewer, AccessScope: "global"},
		Kind:        "user",
		AllProjects: true,
	}
	projectManager := authz.Principal{
		User:        authz.User{ID: userA, Role: authz.RoleDeveloper, AccessScope: "assigned"},
		Kind:        "user",
		AllProjects: false,
		Projects:    map[string]string{projA: "manager"},
	}
	projectMember := authz.Principal{
		User:        authz.User{ID: userB, Role: authz.RoleViewer, AccessScope: "assigned"},
		Kind:        "user",
		AllProjects: false,
		Projects:    map[string]string{projA: "member"},
	}

	personalA := savedviews.SavedView{Visibility: savedviews.VisibilityPersonal, OwnerUserID: userA}
	projectAView := savedviews.SavedView{Visibility: savedviews.VisibilityProject, ProjectID: &projA, OwnerUserID: userA}
	projectBView := savedviews.SavedView{Visibility: savedviews.VisibilityProject, ProjectID: &projB, OwnerUserID: userA}
	installView := savedviews.SavedView{Visibility: savedviews.VisibilityInstallation, OwnerUserID: userA}

	// Personal view: owner can view/edit; other user gets 404
	if err := canViewSavedView(projectManager, personalA); err != nil {
		t.Fatalf("owner could not view personal view: %v", err)
	}
	if err := canEditSavedView(projectManager, personalA.Visibility, personalA.ProjectID, personalA.OwnerUserID); err != nil {
		t.Fatalf("owner could not edit personal view: %v", err)
	}
	if p := usageProblem(t, canViewSavedView(globalViewer, personalA)); p.Status != 404 {
		t.Fatalf("other user viewing personal view gave %d, want 404", p.Status)
	}
	if err := canEditSavedView(globalViewer, savedviews.VisibilityPersonal, nil, globalViewer.UserID()); err != nil {
		t.Fatalf("viewer could not edit own personal view: %v", err)
	}

	// Project view: project manager and global operator can edit; member and global viewer can view but get 403 on edit; outsider gets 404
	if err := canViewSavedView(projectMember, projectAView); err != nil {
		t.Fatalf("project member could not view projectAView: %v", err)
	}
	if p := usageProblem(t, canEditSavedView(projectMember, projectAView.Visibility, projectAView.ProjectID, projectAView.OwnerUserID)); p.Status != 403 {
		t.Fatalf("project member editing projectAView gave %d, want 403", p.Status)
	}
	if err := canEditSavedView(projectManager, projectAView.Visibility, projectAView.ProjectID, projectAView.OwnerUserID); err != nil {
		t.Fatalf("project manager could not edit projectAView: %v", err)
	}
	if p := usageProblem(t, canViewSavedView(projectManager, projectBView)); p.Status != 404 {
		t.Fatalf("outsider viewing projectBView gave %d, want 404", p.Status)
	}
	if p := usageProblem(t, canEditSavedView(projectManager, projectBView.Visibility, projectBView.ProjectID, projectBView.OwnerUserID)); p.Status != 404 {
		t.Fatalf("outsider editing projectBView gave %d, want 404", p.Status)
	}
	if err := canViewSavedView(globalViewer, projectAView); err != nil {
		t.Fatalf("global viewer could not view projectAView: %v", err)
	}
	if p := usageProblem(t, canEditSavedView(globalViewer, projectAView.Visibility, projectAView.ProjectID, projectAView.OwnerUserID)); p.Status != 403 {
		t.Fatalf("global viewer editing projectAView gave %d, want 403", p.Status)
	}
	if err := canEditSavedView(globalOperator, projectAView.Visibility, projectAView.ProjectID, projectAView.OwnerUserID); err != nil {
		t.Fatalf("global operator could not edit projectAView: %v", err)
	}

	// Installation view: global operator can edit; global viewer can view but gets 403 on edit; assigned-scope user gets 404
	if err := canViewSavedView(globalViewer, installView); err != nil {
		t.Fatalf("global viewer could not view installView: %v", err)
	}
	if p := usageProblem(t, canEditSavedView(globalViewer, installView.Visibility, installView.ProjectID, installView.OwnerUserID)); p.Status != 403 {
		t.Fatalf("global viewer editing installView gave %d, want 403", p.Status)
	}
	if err := canEditSavedView(globalOperator, installView.Visibility, installView.ProjectID, installView.OwnerUserID); err != nil {
		t.Fatalf("global operator could not edit installView: %v", err)
	}
	if p := usageProblem(t, canViewSavedView(projectManager, installView)); p.Status != 404 {
		t.Fatalf("assigned user viewing installView gave %d, want 404", p.Status)
	}
}

type savedViewStubQueryer struct {
	view   *savedviews.SavedView
	err    error
	called bool
}

func (s *savedViewStubQueryer) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("unexpected Exec")
}

func (s *savedViewStubQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	panic("unexpected Query")
}

func (s *savedViewStubQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	s.called = true
	return savedViewStubRow{view: s.view, err: s.err}
}

type savedViewStubRow struct {
	view *savedviews.SavedView
	err  error
}

func (r savedViewStubRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	v := r.view
	*(dest[0].(*string)) = v.ID
	*(dest[1].(*string)) = v.Name
	*(dest[2].(*savedviews.Scope)) = v.Scope
	*(dest[3].(*savedviews.Visibility)) = v.Visibility
	*(dest[4].(**string)) = v.ProjectID
	*(dest[5].(*string)) = v.OwnerUserID
	*(dest[6].(*[]byte)) = []byte(`{}`)
	*(dest[7].(*string)) = v.ETag
	*(dest[8].(*time.Time)) = v.CreatedAt
	*(dest[9].(*time.Time)) = v.UpdatedAt
	return nil
}

func TestLoadSavedViewGuardOrdering(t *testing.T) {
	viewID := "33333333-3333-7333-8333-333333333333"
	etag := "44444444-4444-7444-8444-444444444444"
	projA := "11111111-1111-7111-8111-111111111111"
	projB := "22222222-2222-7222-8222-222222222222"
	userA := "aaaaaaaa-aaaa-7aaa-8aaa-aaaaaaaaaaaa"
	userB := "bbbbbbbb-bbbb-7bbb-8bbb-bbbbbbbbbbbb"

	projectManager := authz.Principal{
		User:        authz.User{ID: userA, Role: authz.RoleDeveloper, AccessScope: "assigned"},
		Kind:        "user",
		AllProjects: false,
		Projects:    map[string]string{projA: "manager"},
	}
	projectMember := authz.Principal{
		User:        authz.User{ID: userB, Role: authz.RoleViewer, AccessScope: "assigned"},
		Kind:        "user",
		AllProjects: false,
		Projects:    map[string]string{projA: "member"},
	}
	outsider := authz.Principal{
		User:        authz.User{ID: userB, Role: authz.RoleDeveloper, AccessScope: "assigned"},
		Kind:        "user",
		AllProjects: false,
		Projects:    map[string]string{projB: "manager"},
	}

	view := &savedviews.SavedView{
		ID:          viewID,
		Name:        "Errors",
		Scope:       savedviews.ScopeUsage,
		Visibility:  savedviews.VisibilityProject,
		ProjectID:   &projA,
		OwnerUserID: userA,
		ETag:        etag,
		CreatedAt:   time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		UpdatedAt:   time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
	}

	newReq := func(id, ifMatch string) *http.Request {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/saved-views/"+id, nil)
		req.SetPathValue("saved_view_id", id)
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		return req
	}

	// 1. Invalid UUID fails before querying the database.
	stub := &savedViewStubQueryer{view: view}
	_, err := loadEditableSavedView(newReq("not-a-uuid", `"wrong"`), projectManager, stub)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_identifier" {
		t.Fatalf("invalid id gave %d %s, want 400 invalid_identifier", p.Status, p.Code)
	}
	if stub.called {
		t.Fatal("invalid id queried database unexpectedly")
	}

	// 2. Missing row returns pgx.ErrNoRows before authorization or ETag checks.
	_, err = loadEditableSavedView(newReq(viewID, `"wrong"`), projectManager, &savedViewStubQueryer{err: pgx.ErrNoRows})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing row error = %v, want pgx.ErrNoRows", err)
	}

	// 3. View authorization runs before edit authorization and ETag matching.
	_, err = loadEditableSavedView(newReq(viewID, `"wrong"`), outsider, &savedViewStubQueryer{view: view})
	if p := usageProblem(t, err); p.Status != 404 {
		t.Fatalf("outsider edit guard gave %d, want 404", p.Status)
	}

	// 4. Edit authorization runs after view authorization and before ETag matching.
	loaded, err := loadSavedView(newReq(viewID, `"wrong"`), projectMember, &savedViewStubQueryer{view: view})
	if err != nil {
		t.Fatalf("project member loadSavedView: %v", err)
	}
	if loaded.ID != viewID {
		t.Fatalf("loaded ID = %q, want %q", loaded.ID, viewID)
	}
	_, err = loadEditableSavedView(newReq(viewID, `"wrong"`), projectMember, &savedViewStubQueryer{view: view})
	if p := usageProblem(t, err); p.Status != 403 {
		t.Fatalf("project member edit guard gave %d, want 403", p.Status)
	}

	// 5. ETag mismatch fails after view and edit authorization pass.
	_, err = loadEditableSavedView(newReq(viewID, `"wrong"`), projectManager, &savedViewStubQueryer{view: view})
	if p := usageProblem(t, err); p.Status != 412 || p.Code != "etag_mismatch" {
		t.Fatalf("mismatched ETag gave %d %s, want 412 etag_mismatch", p.Status, p.Code)
	}

	// 6. Matching ETag and authorized editor succeeds.
	loaded, err = loadEditableSavedView(newReq(viewID, `"`+etag+`"`), projectManager, &savedViewStubQueryer{view: view})
	if err != nil {
		t.Fatalf("authorized edit with matching ETag: %v", err)
	}
	if loaded.ID != viewID || loaded.ETag != etag {
		t.Fatalf("loaded = %+v, want ID %q and ETag %q", loaded, viewID, etag)
	}
}
