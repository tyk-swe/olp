package media

import (
	"fmt"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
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
