package httpkit

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestEscapeLikePattern(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain text", in: "prod-", want: "%prod-%"},
		{name: "percent underscore and backslash", in: `100%_test\key`, want: `%100\%\_test\\key%`},
		{name: "underscore only", in: "lk_9f2a", want: `%lk\_9f2a%`},
		{name: "route slug", in: "support-chat", want: "%support-chat%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := EscapeLikePattern(tc.in); got != tc.want {
				t.Errorf("EscapeLikePattern(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestOptionalSearchPattern(t *testing.T) {
	t.Parallel()
	exactLimit := strings.Repeat("a", MaxSearchQueryLength)
	cases := []struct {
		name       string
		raw        string
		wantNil    bool
		want       string
		wantErr    bool
		wantDetail string
	}{
		{name: "empty", raw: "", wantNil: true},
		{name: "whitespace only", raw: "   \t\n ", wantNil: true},
		{name: "trims whitespace and escapes wildcards", raw: `  100%_test\key  `, want: `%100\%\_test\\key%`},
		{name: "200 byte boundary", raw: exactLimit, want: "%" + exactLimit + "%"},
		{name: "200 byte boundary with outer whitespace", raw: "  " + exactLimit + "  ", want: "%" + exactLimit + "%"},
		{
			name:       "201 byte error",
			raw:        strings.Repeat("a", MaxSearchQueryLength+1),
			wantErr:    true,
			wantDetail: "Use a search query of at most 200 characters.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := OptionalSearchPattern(tc.raw, "q")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %v", got)
				}
				p, ok := ProblemFor(err)
				if !ok || p.Status != 422 || p.Field != "q" || p.Detail != tc.wantDetail {
					t.Fatalf("ProblemFor(%v) = (%+v, %v), want 422 field=q detail=%q", err, p, ok, tc.wantDetail)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil {
				if got != nil {
					t.Fatalf("got %q, want nil", *got)
				}
				return
			}
			if got == nil || *got != tc.want {
				t.Fatalf("got %v, want %q", got, tc.want)
			}
		})
	}
}

func TestOptionalProjectScope(t *testing.T) {
	t.Parallel()
	validUUID := uuid.NewString()
	cases := []struct {
		name             string
		raw              string
		wantProjectID    string
		wantInstallation bool
		wantErr          bool
		wantDetail       string
	}{
		{name: "empty", raw: ""},
		{name: "whitespace only", raw: "  \t "},
		{name: "canonicalizes uppercase UUID", raw: "  " + strings.ToUpper(validUUID) + "  ", wantProjectID: validUUID},
		{name: "lowercase installation sentinel", raw: "installation", wantInstallation: true},
		{name: "mixed-case installation sentinel", raw: "  INSTALLATION  ", wantInstallation: true},
		{
			name:       "invalid input",
			raw:        "not-a-uuid",
			wantErr:    true,
			wantDetail: "Use a project UUID or installation.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := OptionalProjectScope(tc.raw, "project_id")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				p, ok := ProblemFor(err)
				if !ok || p.Status != 422 || p.Field != "project_id" || p.Detail != tc.wantDetail {
					t.Fatalf("ProblemFor(%v) = (%+v, %v), want 422 field=project_id detail=%q", err, p, ok, tc.wantDetail)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.InstallationOnly != tc.wantInstallation {
				t.Errorf("InstallationOnly = %v, want %v", got.InstallationOnly, tc.wantInstallation)
			}
			if tc.wantProjectID == "" {
				if got.ProjectID != nil {
					t.Errorf("ProjectID = %q, want nil", *got.ProjectID)
				}
			} else if got.ProjectID == nil || *got.ProjectID != tc.wantProjectID {
				t.Errorf("ProjectID = %v, want %q", got.ProjectID, tc.wantProjectID)
			}
		})
	}
}
