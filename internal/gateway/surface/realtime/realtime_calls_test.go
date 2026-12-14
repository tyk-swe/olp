package realtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"
	"testing/iotest"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/kernel"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func TestParseWebRTCCallRequestRequiresCompleteMultipart(t *testing.T) {
	t.Parallel()
	const sdp = "v=0\r\n"
	const session = `{"type":"transcription","audio":{"input":{"transcription":{"model":"speech"}}}}`
	bound, failure := bindWebRTCSession([]byte(session), "route", "upstream")
	var fields struct {
		Type  string
		Audio struct {
			Input struct{ Transcription struct{ Model string } }
		}
	}
	if failure != nil || json.Unmarshal(bound, &fields) != nil || fields.Type != "transcription" || fields.Audio.Input.Transcription.Model != "speech" {
		t.Fatalf("bound session = %s, %v", bound, failure)
	}
	extra := webrtcPart{header: textproto.MIMEHeader{"Content-Disposition": {`form-data; name="extension"`}}, data: []byte("value")}
	body, contentType, err := buildWebRTCCallsBody([]byte(sdp), bound, extra)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		body  io.Reader
		valid bool
	}{
		{"clean end of form", bytes.NewReader(body), true},
		{"EOF before any multipart data", iotest.ErrReader(io.EOF), false},
		{"body read failure", iotest.ErrReader(io.ErrClosedPipe), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/realtime/calls", test.body)
			request.Header.Set("Content-Type", contentType)
			parsed, failure := parseWebRTCCallRequest(request)
			if !test.valid {
				if parsed != nil || failure == nil || failure.Status != http.StatusBadRequest || failure.Code != "invalid_value" || failure.Param != nil {
					t.Fatalf("got request %+v and error %+v, want a form-level bad request", parsed, failure)
				}
				return
			}
			if failure != nil || parsed == nil || string(parsed.sdp) != sdp || !bytes.Equal(parsed.session, bound) || len(parsed.extra) != 1 || string(parsed.extra[0].data) != "value" {
				t.Fatalf("got request %+v and error %+v, want both form parts unchanged", parsed, failure)
			}
		})
	}
}

type realtimeTestRuntime struct {
	kernel.Runtime
	authority keyauthority.Authority
}

func (r realtimeTestRuntime) Authenticate(string) (*keyauthority.Authority, error) {
	return &r.authority, nil
}

func (r realtimeTestRuntime) RoutingInputs() *signals.Inputs { return nil }

func TestRealtimeReauthorizationKeepsAdmittedBudget(t *testing.T) {
	t.Parallel()
	authority := keyauthority.Authority{
		ID: "key",
		Policy: keyauthority.KeyPolicy{
			Scopes:         []string{"inference"},
			DailyCostLimit: new("5"),
		},
	}
	for _, tc := range []struct {
		name string
		now  keyauthority.Authority
		want error
	}{
		{"unchanged budget", authority, nil},
		{"revoked key", keyauthority.Authority{ID: authority.ID, Policy: authority.Policy, RevokedAt: new(time.Now())}, errRealtimeAuthorityRevoked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := kernel.New(kernel.Options{
				Runtime: realtimeTestRuntime{authority: tc.now},
				Egress:  &egress.Policy{},
				Log:     slog.New(slog.DiscardHandler),
				Getenv:  func(string) string { return "" },
			}, kernel.Config{})
			x := &kernel.Run{}
			x.Plan.Leg.Route = &routing.Route{Slug: "realtime"}
			server.Entry.BindAuthority(x, authority)
			st := relayState{surface: surface{kernel: Dependencies{
				Entry: server.Entry, Plan: server.Plan, Settle: server.Settle,
				Retained: server.Retained, Sessions: server.Sessions, Egress: server.Services.Egress,
				Log: server.Services.Log, Limits: server.Services.UnboundedPinLimits, PinEligibility: server.Services.PinEligibility,
			}}, x: x, p: &kernel.Pin{}, keyID: authority.ID}
			if reason, err := st.reauthorize(t.Context()); !errors.Is(err, tc.want) {
				t.Fatalf("reauthorize = %q, %v, want %v", reason, err, tc.want)
			}
		})
	}
}
