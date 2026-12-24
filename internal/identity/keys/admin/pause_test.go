package admin

import (
	"testing"
	"time"
)

func TestPauseAndResumeDecisions(t *testing.T) {
	now := time.Now()
	paused, revoked, expired, future := now, now, now.Add(-time.Minute), now.Add(time.Hour)
	for _, tc := range []struct {
		name    string
		key     storedKey
		change  pauseChange
		wantErr bool
	}{
		{name: "pause active", key: storedKey{}, change: pauseKey},
		{name: "pause already paused", key: storedKey{paused: &paused}, change: pauseKey, wantErr: true},
		{name: "pause revoked", key: storedKey{revoked: &revoked}, change: pauseKey, wantErr: true},
		{name: "resume paused", key: storedKey{paused: &paused, expires: &future}, change: resumeKey},
		{name: "resume not paused", key: storedKey{}, change: resumeKey, wantErr: true},
		{name: "resume expired", key: storedKey{paused: &paused, expires: &expired}, change: resumeKey, wantErr: true},
		{name: "resume revoked wins", key: storedKey{paused: &paused, revoked: &revoked}, change: resumeKey, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.change.decide(tc.key, now); (err != nil) != tc.wantErr {
				t.Fatalf("decision error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestPauseChangeEvents(t *testing.T) {
	t.Parallel()
	if pauseKey.event != auditActionPause {
		t.Errorf("pauseKey.event = %q, want %q", pauseKey.event, auditActionPause)
	}
	if pauseKey.event != "api_key.pause" {
		t.Errorf("pauseKey.event = %q, want %q", pauseKey.event, "api_key.pause")
	}
	if resumeKey.event != auditActionResume {
		t.Errorf("resumeKey.event = %q, want %q", resumeKey.event, auditActionResume)
	}
	if resumeKey.event != "api_key.resume" {
		t.Errorf("resumeKey.event = %q, want %q", resumeKey.event, "api_key.resume")
	}
	if auditActionRevoke != "api_key.revoke" {
		t.Errorf("auditActionRevoke = %q, want %q", auditActionRevoke, "api_key.revoke")
	}
}
