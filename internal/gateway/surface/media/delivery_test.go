package media

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type delayedMediaWriter struct {
	*httptest.ResponseRecorder
	stallFrame    string
	honorDeadline bool
	deadline      time.Time
}

func (w *delayedMediaWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *delayedMediaWriter) Write(data []byte) (int, error) {
	if strings.Contains(string(data), w.stallFrame) {
		if w.honorDeadline && !w.deadline.IsZero() && time.Until(w.deadline) < 3*time.Second {
			time.Sleep(time.Until(w.deadline))
			return 0, os.ErrDeadlineExceeded
		}
		time.Sleep(3 * time.Second)
	}
	return w.ResponseRecorder.Write(data)
}

func TestMediaStreamBackpressure(t *testing.T) {
	t.Parallel()
	const (
		delta    = "data: {\"type\":\"speech.audio.delta\",\"audio\":\"AAAA\"}\n\n"
		terminal = "data: {\"type\":\"speech.audio.done\"}\n\n"
	)
	for _, tc := range []struct {
		name, stallFrame, wantBody string
		route                      time.Duration
		honorDeadline, timeout     bool
	}{
		{name: "slow client outlasts upstream idle window", stallFrame: delta, wantBody: delta + terminal, route: 5 * time.Second},
		{name: "route expires with terminal buffered", stallFrame: delta, wantBody: delta, route: 2 * time.Second, timeout: true},
		{name: "terminal write returns after route expiry", stallFrame: terminal, wantBody: delta + terminal, route: 2 * time.Second, timeout: true},
		{name: "blocked client write hits route deadline", stallFrame: delta, route: 2 * time.Second, honorDeadline: true, timeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gw := kernel.New(kernel.Options{
					Runtime: stubRuntime{},
					Egress:  &egress.Policy{},
					Log:     slog.New(slog.DiscardHandler),
					Getenv:  func(string) string { return "" },
				}, kernel.Config{MaxEventBytes: 4096})
				s := surface{kernel: Dependencies{
					Entry: gw.Entry, Plan: gw.Plan, Execute: gw.Execute,
					Settle: gw.Settle, ResolveSlotSecrets: gw.Services.ResolveSlotSecrets, Log: gw.Services.Log,
				}}
				w := &delayedMediaWriter{ResponseRecorder: httptest.NewRecorder(), stallFrame: tc.stallFrame, honorDeadline: tc.honorDeadline}
				r := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
				x := gw.Entry.SessionCall(w, r, wire.Speech, "streaming")
				request, failure := media.DecodeSpeech([]byte(`{"model":"speech","input":"hello","voice":"alloy","stream_format":"sse"}`))
				if failure != nil {
					t.Fatal(failure)
				}
				route, cancelRoute := context.WithTimeout(t.Context(), tc.route)
				defer cancelRoute()
				ctx, idle, cancel := mediaAttemptContext(route, true, time.Second)
				defer cancel()
				stream := io.NopCloser(strings.NewReader(delta + terminal))
				_, committed, end := s.streamMediaEvents(ctx, w, x, request, stream, encodedMedia{}, idle)
				if !committed || w.Body.String() != tc.wantBody {
					t.Fatalf("committed %t, streamed %q, want %q", committed, w.Body.String(), tc.wantBody)
				}
				if tc.timeout && (end == nil || end.Class() != kernel.ClassTimeout) || !tc.timeout && end != nil {
					t.Fatalf("stream failure = %v, want timeout = %t", end, tc.timeout)
				}
			})
		})
	}
}

type stubRuntime struct {
	release.Credentials
}

func (stubRuntime) Release() *release.Release                               { return nil }
func (stubRuntime) RoutingInputs() *signals.Inputs                          { return nil }
func (stubRuntime) Authenticate(string) (*authority.Authority, error)       { return nil, nil }
func (stubRuntime) CheckRouteFidelity(context.Context, routing.Route) error { return nil }
func (stubRuntime) GrantGeneration(string) int64                            { return 0 }
func (stubRuntime) CredentialRefused(string, int64)                         {}

type captureSink struct {
	mu   sync.Mutex
	envs []events.Envelope
}

func (c *captureSink) Terminal(env events.Envelope) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.envs = append(c.envs, env)
}

func (c *captureSink) last(t *testing.T) events.Envelope {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.envs) == 0 {
		t.Fatal("expected a terminal envelope")
	}
	return c.envs[len(c.envs)-1]
}

func TestStoredVideoListKeepsFailureCode(t *testing.T) {
	t.Parallel()
	const code = "cancelled"
	job := mediaJobResult(&jobs.Record{ID: "local", RouteSlug: "studio", State: jobs.Failed, ErrorClass: new(code)})
	body, failure := media.EncodeVideoListResponse(&media.VideoListResult{Jobs: []media.VideoJobResult{job}})
	if failure != nil {
		t.Fatal(failure)
	}
	var list struct {
		Data []struct {
			Error struct{ Code, Message string }
		}
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Data) != 1 {
		t.Fatalf("unexpected video list = %s (%v)", body, err)
	}
	if got := list.Data[0].Error; got.Code != code || got.Message != code {
		t.Fatalf("video list = %s, want stored failure code %q", body, code)
	}
}

func TestStoredVideoResponsesKeepFailedAttemptsUncommitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, body string
		family             wire.Format
		facts              []events.AttemptFact
	}{
		{
			name: "list after a failed poll", method: http.MethodGet, family: wire.VideoList,
			body: `{"data":[{"id":"stored-video"}]}`,
			facts: []events.AttemptFact{
				{Class: kernel.ClassSuccess, Status: http.StatusOK, Committed: true},
				{Class: kernel.ClassUpstreamServer, Status: http.StatusServiceUnavailable},
			},
		},
		{
			name: "transformed delete after upstream 404", method: http.MethodDelete, family: wire.VideoDelete,
			body:  `{"id":"stored-video","deleted":true}`,
			facts: []events.AttemptFact{{Class: kernel.ClassUpstreamClient, Status: http.StatusNotFound}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &captureSink{}
			gw := kernel.New(kernel.Options{
				Runtime: stubRuntime{},
				Egress:  &egress.Policy{},
				Log:     slog.New(slog.DiscardHandler),
				Sink:    sink,
				Getenv:  func(string) string { return "" },
			}, kernel.Config{})
			s := surface{kernel: Dependencies{
				Entry: gw.Entry, Plan: gw.Plan, Execute: gw.Execute,
				Settle: gw.Settle, ResolveSlotSecrets: gw.Services.ResolveSlotSecrets, Log: gw.Services.Log,
			}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				x := gw.Entry.SessionCall(w, r, tc.family, "unary")
				for _, fact := range tc.facts {
					x.Accounting.NoteAttempt(fact)
				}
				delivered := s.deliverMediaJSON(w, x, http.StatusOK, false, []byte(tc.body))
				gw.Settle.Finish(x, &delivered.outcome, delivered.status)
			}))
			defer server.Close()
			req, err := http.NewRequestWithContext(t.Context(), tc.method, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != http.StatusOK || string(body) != tc.body {
				t.Fatalf("response = %d, %s, %v", response.StatusCode, body, err)
			}
			env := sink.last(t)
			if !env.Committed || len(env.Attempts) != len(tc.facts) {
				t.Fatalf("response committed = %v, attempts = %+v", env.Committed, env.Attempts)
			}
			for i, want := range tc.facts {
				if got := env.Attempts[i]; got.Committed != want.Committed || got.Status != want.Status || got.Class != want.Class {
					t.Fatalf("attempt %d changed after delivery: %+v", i, got)
				}
			}
		})
	}
}

func TestFormatSSEFrameAndApplyObservedUsage(t *testing.T) {
	t.Parallel()
	id := "evt-1"
	retry := uint64(500)
	event := "speech.audio.delta"
	frame := sse.Frame{ID: &id, RetryMS: &retry, Event: &event, Data: "line1\nline2"}

	if got, want := string(formatSSEFrame(frame, false)), "event: speech.audio.delta\ndata: line1\ndata: line2\n\n"; got != want {
		t.Fatalf("non-strict frame = %q, want %q", got, want)
	}
	if got, want := string(formatSSEFrame(frame, true)), "id: evt-1\nretry: 500\nevent: speech.audio.delta\ndata: line1\ndata: line2\n\n"; got != want {
		t.Fatalf("strict frame = %q, want %q", got, want)
	}

	in, out, cached := int64(3), int64(9), int64(1)
	u := applyObservedUsage(nil, &media.MediaUsage{Input: &in, Output: &out, Cached: &cached})
	if u == nil || u.InputTokens != 3 || u.OutputTokens != 9 || u.TotalTokens != 12 || u.CachedInputTokens == nil || *u.CachedInputTokens != 1 {
		t.Fatalf("unexpected usage: %+v", u)
	}
	units := "2"
	withUnits := applyTerminalUnits(u, &units)
	if withUnits.MediaUnits == nil || *withUnits.MediaUnits != "2" || u.MediaUnits != nil {
		t.Fatalf("applyTerminalUnits did not preserve immutability: got %+v, original %+v", withUnits, u)
	}
}

func TestStreamUsageKeepsTokenDetailsAcrossFrames(t *testing.T) {
	t.Parallel()
	input := media.ObserveMediaUsage(`{"usage":{"input_tokens":5}}`, media.OpTranscription)
	details := media.ObserveMediaUsage(`{"usage":{"input_token_details":{"audio_tokens":4,"cached_tokens":1}}}`, media.OpTranscription)
	output := media.ObserveMediaUsage(`{"usage":{"output_tokens":2}}`, media.OpTranscription)
	withDetails := applyObservedUsage(applyObservedUsage(nil, input), details)
	got := applyObservedUsage(withDetails, output)
	if got == nil || got.TotalTokens != 7 || got.AudioInputTokens == nil || *got.AudioInputTokens != 4 || got.CachedInputTokens == nil || *got.CachedInputTokens != 1 {
		t.Fatalf("split usage = %+v, want seven tokens including four audio inputs and one cached input", got)
	}
}
