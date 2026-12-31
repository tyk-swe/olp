package code

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type endUserAuthFixture struct {
	auth authority.Authority
	key  *secrets.AuthKey
}

func (f endUserAuthFixture) Authenticate(string) (*authority.Authority, error) {
	return &f.auth, nil
}

func (f endUserAuthFixture) EndUserDigest(projectID *string, identifier string) string {
	return secrets.DigestEndUser(f.key, projectID, identifier)
}

func TestReconcileCodePermitO1EndUserComparison(t *testing.T) {
	t.Parallel()

	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	projectID := "11111111-2222-3333-4444-555555555555"
	headerSource := "header"
	templates := authority.LimitTemplates{
		"pro": {RequestsPerMinute: new(int64(120))},
	}
	proTier := "pro"
	proEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, false)
	if err != nil {
		t.Fatal(err)
	}
	blockedEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, true)
	if err != nil {
		t.Fatal(err)
	}

	entries := make(map[string]authority.ProjectEndUserEntry, 5000)
	var targetDigest string
	for i := range 5000 {
		digest := secrets.DigestEndUser(authKey, &projectID, fmt.Sprintf("user_%05d", i))
		entries[digest] = proEntry
		if i == 100 {
			targetDigest = digest
		}
	}

	baseAuth := authority.Authority{
		ID:              "key-1",
		LookupID:        "lookup-1",
		ProjectID:       &projectID,
		ProjectEndUsers: authority.NewProjectEndUsers(entries),
		Policy: authority.KeyPolicy{
			EndUserSource: &headerSource,
		},
	}.WithRequestContext(nil, targetDigest)

	gate := ingress.NewGate(endUserAuthFixture{auth: baseAuth, key: authKey}, nil, nil, 0, time.Now)
	f := &Forwarder{gate: gate}
	initialLease := &admission.Lease{}
	target := codeTarget{}

	// Matching scoped 1-entry permit against 5,000-entry cached authority must NOT trigger re-reservation.
	req := codeRequest{
		r:     httptest.NewRequest(http.MethodPost, "/v1/responses", nil),
		route: code.Route{ID: "route-1", Slug: "code-main", ProjectID: projectID},
	}
	req.r.Header.Set("X-OLP-End-User", "user_00100")

	permit := sessions.Permit{
		Authority: authority.Authority{
			ID:              "key-1",
			LookupID:        "lookup-1",
			ProjectID:       &projectID,
			ProjectEndUsers: authority.NewScopedProjectEndUsers(true, targetDigest, &proEntry),
			Policy:          baseAuth.Policy,
		},
		Pin:     code.Pin{AccountID: "acct-1", Principal: "p-1"},
		Account: code.Account{ID: "acct-1", Principal: "p-1"},
	}

	// Note: f.admission is nil; if reconcileCodePermit falsely saw changed==true, calling f.admission.ReserveCodeRate would panic.
	gotLease, _, err := f.reconcileCodePermit(req, &permit, initialLease, baseAuth, nil, target, "gpt-5")
	if err != nil {
		t.Fatalf("reconcileCodePermit matching scoped entry failed: %v", err)
	}
	if gotLease != initialLease {
		t.Fatal("reconcileCodePermit replaced lease despite unchanged active end-user entry")
	}

	// When registry transitions from inactive (cached nil) to active (scoped active empty) and EndUserSource==nil,
	// reconcileCodePermit must detect the change and fail with code_end_user_invalid (end_user_source_required).
	noSourceAuth := authority.Authority{
		ID:        "key-1",
		LookupID:  "lookup-1",
		ProjectID: &projectID,
	}
	permitActiveRegistry := sessions.Permit{
		Authority: authority.Authority{
			ID:              "key-1",
			LookupID:        "lookup-1",
			ProjectID:       &projectID,
			ProjectEndUsers: authority.NewScopedProjectEndUsers(true, "", nil),
		},
		Pin:     code.Pin{AccountID: "acct-1", Principal: "p-1"},
		Account: code.Account{ID: "acct-1", Principal: "p-1"},
	}
	_, _, err = f.reconcileCodePermit(req, &permitActiveRegistry, initialLease, noSourceAuth, nil, target, "gpt-5")
	var refusal *code.Refusal
	if err == nil || !asRefusal(err, &refusal) || refusal.Status != 400 || refusal.Code != "code_end_user_invalid" {
		t.Fatalf("active registry with EndUserSource==nil: got %v, want 400 code_end_user_invalid", err)
	}

	// When active end user becomes blocked in fresh scoped authority, changed==true triggers codeRateAuthority.
	// Providing a different header proves codeRateAuthority actually ran and returned code_end_user_changed.
	reqChangedUser := codeRequest{
		r:     httptest.NewRequest(http.MethodPost, "/v1/responses", nil),
		route: code.Route{ID: "route-1", Slug: "code-main", ProjectID: projectID},
	}
	reqChangedUser.r.Header.Set("X-OLP-End-User", "user_00101")
	permitBlocked := sessions.Permit{
		Authority: authority.Authority{
			ID:              "key-1",
			LookupID:        "lookup-1",
			ProjectID:       &projectID,
			ProjectEndUsers: authority.NewScopedProjectEndUsers(true, targetDigest, &blockedEntry),
			Policy:          baseAuth.Policy,
		},
		Pin:     code.Pin{AccountID: "acct-1", Principal: "p-1"},
		Account: code.Account{ID: "acct-1", Principal: "p-1"},
	}
	_, _, err = f.reconcileCodePermit(reqChangedUser, &permitBlocked, initialLease, baseAuth, nil, target, "gpt-5")
	if err == nil || !asRefusal(err, &refusal) || refusal.Status != 409 || refusal.Code != "code_end_user_changed" {
		t.Fatalf("blocked user reconciliation: got %v, want 409 code_end_user_changed", err)
	}
}

func asRefusal(err error, target **code.Refusal) bool {
	r, ok := err.(*code.Refusal)
	if ok {
		*target = r
	}
	return ok
}
