package media

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestVideoJobFailuresAndStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind   jobs.Kind
		status int
		code   string
	}{
		{jobs.KindInvalid, 400, "invalid_request"},
		{jobs.KindNotFound, 404, "media_job_not_found"},
		{jobs.KindChanged, 409, "media_job_changed"},
		{jobs.KindConflict, 409, "media_job_upstream_conflict"},
	} {
		got := jobError(fmt.Errorf("lookup: %w", &jobs.Error{Kind: tc.kind, Message: "bad cursor"}))
		if got.Status != tc.status || got.Code != tc.code {
			t.Errorf("%v mapped to %+v", tc.kind, got)
		}
	}
	for state, status := range map[jobs.State]string{jobs.Queued: "queued", jobs.Running: "in_progress", jobs.Succeeded: "completed", jobs.Failed: "failed", jobs.Cancelled: "cancelled"} {
		got := mediaJobResult(&jobs.Record{State: state, CreatedAt: time.Unix(100, 0), ExpiresAt: new(time.Unix(300, 0))})
		if got.Status != status || got.CreatedAt == nil || *got.CreatedAt != 100 || got.CompletedAt != nil ||
			got.ExpiresAt == nil || *got.ExpiresAt != 300 {
			t.Errorf("%s projected as %+v", state, got)
		}
	}
}

func TestVideoDeleteRequiresConfirmationOrUpstreamAbsence(t *testing.T) {
	t.Parallel()
	for _, status := range []int{404, 403, 503} {
		failure := kernel.NewAttemptFailure(kernel.AttemptFailureSpec{Class: kernel.ClassUpstreamClient, Status: status})
		if got := videoUndeleted(nil, failure); (got == nil) != (status == 404) || got != nil && got.Status != status {
			t.Errorf("%d became %v", status, got)
		}
	}
	if got := videoUndeleted(nil, nil); got == nil || got.Class() != kernel.ClassProtocol {
		t.Fatalf("missing receipt %v", got)
	}
	negative := &transport.Result{Payload: transport.Deleted{VideoDeleteResult: &media.VideoDeleteResult{Deleted: false}}}
	if got := videoUndeleted(negative, nil); got == nil || got.Status != 502 {
		t.Fatalf("negative receipt %v", got)
	}
	confirmed := &transport.Result{Payload: transport.Deleted{VideoDeleteResult: &media.VideoDeleteResult{Deleted: true, Extra: map[string]json.RawMessage{"revision": []byte("2")}}}}
	if got := videoUndeleted(confirmed, nil); got != nil {
		t.Fatal(got)
	}
	for _, result := range []*transport.Result{nil, confirmed} {
		body, failure := videoDeletion(&jobs.Record{ID: "local"}, "native", result)
		var receipt struct {
			ID       string
			Deleted  bool
			Revision int
		}
		if failure != nil || json.Unmarshal(body, &receipt) != nil || receipt.ID != "local" || !receipt.Deleted ||
			result != nil && receipt.Revision != 2 {
			t.Fatalf("delete %s %v", body, failure)
		}
	}
}

type videoRuntime struct {
	stubRuntime
	current *release.Release
}

func (r videoRuntime) Release() *release.Release { return r.current }

func TestVideoRefreshUsesCurrentLimitsWithPinnedCredentials(t *testing.T) {
	t.Parallel()
	id, slotID := uuid.NewString(), uuid.NewString()
	current := routing.Provider{
		Name:     "video",
		Identity: config.Identity[string]{Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: "1", Endpoint: "https://video.invalid/v1", AuthMode: "api_key"},
		ID:       id, RevisionID: uuid.NewString(),
		Limits: &routing.Limits{MaxConcurrency: new(int64(8))},
		Slots:  []routing.Slot{{ID: slotID, Name: "default", Weight: 1, Limits: routing.Limits{RequestsPerMinute: new(int64(20))}}},
	}
	published, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers:  map[string]routing.Provider{id: current},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gw := kernel.New(kernel.Options{Runtime: videoRuntime{current: published}, Egress: &egress.Policy{}, Log: slog.New(slog.DiscardHandler), Getenv: func(string) string { return "" }}, kernel.Config{})
	x := gw.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), wire.VideoGet, "unary")
	stored := routing.Provider{ID: id, RevisionID: "old"}
	slot := routing.Slot{ID: slotID, CredentialID: new("original"), Limits: routing.Limits{MaxConcurrency: new(int64(5))}}
	provider, refreshed := currentVideoLimits(x, stored, slot)
	if provider.RevisionID != "old" || provider.Limits == nil || provider.Limits.MaxConcurrency == nil ||
		*provider.Limits.MaxConcurrency != 8 {
		t.Fatalf("pinned provider limits %+v revision %q", provider.Limits, provider.RevisionID)
	}
	if refreshed.CredentialID == nil || *refreshed.CredentialID != "original" || refreshed.RequestsPerMinute == nil ||
		*refreshed.RequestsPerMinute != 20 || refreshed.MaxConcurrency != nil {
		t.Fatalf("refreshed slot %+v", refreshed)
	}
	started := events.AttemptFact{CredentialID: "original", CredentialVersion: 3, BudgetExempt: true}
	caller := routing.Provider{Identity: config.Identity[string]{CredentialSource: "caller"}}
	got := videoCredentialFact(x, caller, started)
	if got.CredentialID != "" || got.CredentialVersion != 0 || got.CredentialSource != "caller" || got.BudgetExempt != x.CallerCostExempt() {
		t.Fatalf("caller fact %+v", got)
	}
	if managed := videoCredentialFact(x, stored, started); managed.CredentialID != "original" || managed.CredentialVersion != 3 {
		t.Fatalf("managed fact %+v", managed)
	}
}

func TestStrictVideoPollRequiresPinnedIdentity(t *testing.T) {
	t.Parallel()
	job := media.VideoGet{ID: "native"}
	record := &jobs.Record{StrictContract: true, UpstreamJobID: new("native"), UpstreamModel: "served", ProviderID: "provider", ProviderRevisionID: "revision"}
	target := jobs.Resolved{Target: transport.Target{Config: connectors.Config{Kind: connectors.KindOpenAI, AuthMode: connectors.AuthAPIKey}}}
	template, err := videoJobContract(record, target, job)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"native", "another"} {
		doc, err := oif.ParseJSON([]byte(`{"object":"video","id":"`+id+`","model":"served","status":"queued"}`), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if err := strictVideoResult(template, job, record, &transport.Result{Source: doc}); (err == nil) != (id == "native") {
			t.Errorf("poll %s %v", id, err)
		}
	}
	if err := strictVideoResult(template, job, record, &transport.Result{}); err == nil {
		t.Error("accepted poll with no native result")
	}
}
