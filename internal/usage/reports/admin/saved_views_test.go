package admin

import (
	"testing"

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
