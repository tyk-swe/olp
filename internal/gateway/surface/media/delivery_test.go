package media

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	mediacontract "github.com/tyk-swe/olp/internal/connectors/contracts/media"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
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

func TestFormatSSEFrameSanitizesLineEndings(t *testing.T) {
	t.Parallel()
	id := "evt-1\rid: forged\n"
	retry := uint64(500)
	event := "speech.audio.delta\revent: injected\n"
	frame := sse.Frame{
		ID:      &id,
		RetryMS: &retry,
		Event:   &event,
		Data:    "hello\rworld\r\nok\revent: fake\r\rdata: second",
	}

	for _, strict := range []bool{false, true} {
		encoded := formatSSEFrame(frame, strict)
		if bytes.IndexByte(encoded, '\r') >= 0 {
			t.Fatalf("strict=%v emitted raw CR: %q", strict, encoded)
		}
		dec := sse.NewDecoder(bytes.NewReader(encoded), len(encoded))
		got, err := dec.NextFrame()
		if err != nil {
			t.Fatalf("strict=%v NextFrame error = %v", strict, err)
		}
		if strict {
			if got.ID == nil || *got.ID != "evt-1id: forged" {
				t.Fatalf("strict=%v decoded ID = %v, want %q", strict, got.ID, "evt-1id: forged")
			}
			if got.RetryMS == nil || *got.RetryMS != 500 {
				t.Fatalf("strict=%v decoded RetryMS = %v, want 500", strict, got.RetryMS)
			}
		} else if got.ID != nil || got.RetryMS != nil {
			t.Fatalf("strict=false should omit ID and RetryMS, got %+v", got)
		}
		if got.Event == nil || *got.Event != "speech.audio.deltaevent: injected" {
			t.Fatalf("strict=%v decoded Event = %v, want %q", strict, got.Event, "speech.audio.deltaevent: injected")
		}
		wantData := "hello\nworld\nok\nevent: fake\n\ndata: second"
		if got.Data != wantData {
			t.Fatalf("strict=%v decoded Data = %q, want %q", strict, got.Data, wantData)
		}
		if extra, err := dec.NextFrame(); err != io.EOF {
			t.Fatalf("strict=%v split into extra frame (%+v, %v)", strict, extra, err)
		}
	}
}

func TestMediaBillingEvidence(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{-1, 1e18, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if u := durationUsage(&v); u != nil {
			t.Errorf("billed invalid duration %v as %+v", v, u)
		}
	}
	tokens := &media.ImageUsage{InputTokens: 4, OutputTokens: 3, TotalTokens: 7, CachedAudioInputTokens: new(int64(2))}
	for _, tc := range []struct {
		name    string
		payload transport.Payload
		units   string
		total   int64
	}{
		{"duration takes precedence", transport.Transcript{TranscriptionResult: &media.TranscriptionResult{DurationSeconds: new(0.0), UsageSeconds: new(2.5)}}, "0.000000", 0},
		{"subtitle fallback", transport.Text{Usage: &media.TranscriptionResult{UsageSeconds: new(2.1234569)}}, "2.123457", 0},
		{"tokens replace duration", transport.Text{Usage: &media.TranscriptionResult{Tokens: tokens, DurationSeconds: new(5.0)}}, "", 7},
		{"speech characters", transport.Audio{BilledCharacters: new(int64(12))}, "12", 0},
		{"tokens replace characters", transport.Audio{Tokens: tokens, BilledCharacters: new(int64(12))}, "", 7},
		{"images and tokens", transport.Images{ImageResult: &media.ImageResult{Images: make([]media.ImageArtifact, 2), Usage: tokens}}, "2", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := mediaUsage(nil, &transport.Result{Payload: tc.payload})
			if u == nil || u.TotalTokens != tc.total || (tc.units == "") != (u.MediaUnits == nil) || u.MediaUnits != nil && *u.MediaUnits != tc.units {
				t.Fatalf("usage = %+v", u)
			}
			if tc.total > 0 && (u.CachedAudioInputTokens == nil || *u.CachedAudioInputTokens != 2) {
				t.Errorf("lost cached audio usage %+v", u)
			}
		})
	}
}

func TestMediaEventClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ data, event, want string }{
		{"[DONE]", "", "done"},
		{`{"type":"delta","error":null}`, "", "delta"},
		{`{"type":"delta"}`, "complete", "complete"},
		{`{"type":"delta","error":{}}`, "", ""},
		{`{"type":"delta"}`, "error", ""},
		{`{"type":"error"}`, "", ""},
		{"{", "delta", ""},
	} {
		got, seq, err := parseMediaEvent(sse.Frame{Data: tc.data, Event: &tc.event}, nil, mediacontract.Bound{}, 8)
		if got != tc.want || seq != 8 || (err != nil) != (tc.want == "") {
			t.Errorf("%s %s yielded %q, %d, %v", tc.event, tc.data, got, seq, err)
		}
	}
}

type mediaRecorder struct{ *httptest.ResponseRecorder }

func (mediaRecorder) SetWriteDeadline(time.Time) error { return nil }

func mediaDelivery(t *testing.T) (surface, mediaRecorder, *kernel.Run) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	gw := kernel.New(kernel.Options{Runtime: stubRuntime{}, Log: log, Egress: &egress.Policy{}, Getenv: func(string) string { return "" }}, kernel.Config{})
	w := mediaRecorder{httptest.NewRecorder()}
	return surface{kernel: Dependencies{Entry: gw.Entry, Log: log}, spool: spool}, w, gw.Entry.SessionCall(w, httptest.NewRequest("GET", "/", nil), wire.VideoContent, "unary")
}

func stageMedia(t *testing.T, s surface, body string) *staging.Artifact {
	t.Helper()
	a, err := s.spool.Put(t.Context(), staging.Upload{Filename: "content", ContentType: "video/mp4", MaximumLength: 1024, Body: strings.NewReader(body)})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestStrictVideoArtifactDelivery(t *testing.T) {
	t.Parallel()
	s, w, x := mediaDelivery(t)
	a := stageMedia(t, s, "clip")
	result := &transport.Result{Payload: transport.Content{Artifact: a}}
	if err := strictVideoResult(nil, media.VideoContent{}, &jobs.Record{}, result); err != nil {
		t.Fatal(err)
	}
	if err := strictVideoResult(nil, media.VideoContent{}, &jobs.Record{}, &transport.Result{}); err == nil {
		t.Fatal("accepted missing content")
	}
	got := s.writeMediaResult(w, x, nil, result, 200, "")
	if !got.outcome.Committed || w.Body.String() != "clip" || w.Header().Get("Content-Length") != "4" ||
		w.Header().Get("Content-Type") != a.ContentType || s.spool.UsedBytes() != 0 {
		t.Fatalf("delivery %+v %v %s", got, w.Header(), w.Body)
	}
	missing := s.streamMediaArtifact(httptest.NewRecorder(), x, 200, false, a)
	if missing.status != 502 || missing.outcome.Committed {
		t.Fatalf("missing artifact %+v", missing)
	}
}

func TestSubtitleDelivery(t *testing.T) {
	t.Parallel()
	for format, mime := range map[string]string{"srt": "application/x-subrip", "vtt": "text/vtt", "text": "text/plain"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			s, w, x := mediaDelivery(t)
			result := &transport.Result{Payload: transport.Text{Format: format, Body: []byte("café\n")}}
			got := s.writeMediaResult(w, x, nil, result, 200, "")
			if got.status != 200 || w.Body.String() != "café\n" || w.Header().Get("Content-Type") != mime+"; charset=utf-8" {
				t.Fatalf("subtitle %d %s %v", got.status, w.Body, w.Header())
			}
		})
	}
}

func TestVideoUsageIsChargedOnlyOnCreation(t *testing.T) {
	t.Parallel()
	form := staging.FormOf([]staging.Field{{Name: "model", Value: staging.Text("studio")}, {Name: "prompt", Value: staging.Text("sunset")}, {Name: "seconds", Value: staging.Text("7")}}, false)
	request, bad := media.DecodeVideoCreate(form)
	if bad != nil {
		t.Fatal(bad)
	}
	reserve := videoCreateUsage(request)
	if reserve.Fixed() == nil || reserve.Fixed().MediaUnits == nil || *reserve.Fixed().MediaUnits != "7" {
		t.Fatalf("reservation %+v", reserve)
	}
	result := &transport.Result{Payload: transport.Video{VideoJobResult: &media.VideoJobResult{Seconds: new("6")}}}
	if u := mediaUsage(request, result); u == nil || u.MediaUnits == nil || *u.MediaUnits != "6" {
		t.Fatalf("creation usage %+v", u)
	}
	if u := mediaUsage(nil, result); u != nil {
		t.Fatalf("retrieval billed %+v", u)
	}
}

func TestMediaDeliveryErrorHeaders(t *testing.T) {
	t.Parallel()

	t.Run("writeEncodingFailure emits telemetry after attempt", func(t *testing.T) {
		t.Parallel()
		_, _, x := mediaDelivery(t)
		x.Accounting.NoteAttempt(events.AttemptFact{Ordinal: 1, VendorID: "openai", UpstreamModel: "whisper-1"})
		rec := httptest.NewRecorder()
		got := writeEncodingFailure(rec, x, &media.Error{Status: http.StatusBadGateway, Code: "provider_protocol_error", Message: "bad transcript"})
		if got.status != http.StatusBadGateway || rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d/%d, want 502", got.status, rec.Code)
		}
		if rec.Header().Get("X-Olp-Attempts") != "1" || rec.Header().Get("X-Olp-Retries") != "0" || rec.Header().Get("X-Olp-Fallbacks") != "0" {
			t.Errorf("missing telemetry headers: %v", rec.Header())
		}
		if rec.Header().Get("X-Olp-Overhead-Duration-Ms") == "" {
			t.Errorf("missing X-Olp-Overhead-Duration-Ms header")
		}
		if rec.Header().Get("X-Olp-Cost") != "" {
			t.Errorf("unexpected X-Olp-Cost = %q on error", rec.Header().Get("X-Olp-Cost"))
		}
	})

	t.Run("streamMediaArtifact missing staged file emits telemetry after attempt", func(t *testing.T) {
		t.Parallel()
		s, _, x := mediaDelivery(t)
		x.Accounting.NoteAttempt(events.AttemptFact{Ordinal: 1, VendorID: "openai", UpstreamModel: "tts-1"})
		rec := httptest.NewRecorder()
		missing := s.streamMediaArtifact(rec, x, http.StatusOK, true, &staging.Artifact{Handle: staging.Handle("missing")})
		if missing.status != http.StatusBadGateway || rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d/%d, want 502", missing.status, rec.Code)
		}
		if rec.Header().Get("X-Olp-Attempts") != "1" || rec.Header().Get("X-Olp-Overhead-Duration-Ms") == "" {
			t.Errorf("missing telemetry headers: %v", rec.Header())
		}
	})

	t.Run("failMediaOutcome emits telemetry after attempt and omits pre-dispatch", func(t *testing.T) {
		t.Parallel()
		gw := kernel.New(kernel.Options{
			Runtime: stubRuntime{},
			Egress:  &egress.Policy{},
			Log:     slog.New(slog.DiscardHandler),
			Getenv:  func(string) string { return "" },
		}, kernel.Config{})
		s := surface{kernel: Dependencies{Entry: gw.Entry, Settle: gw.Settle, Log: gw.Services.Log}}
		pre := httptest.NewRecorder()
		xPre := gw.Entry.SessionCall(pre, httptest.NewRequest(http.MethodPost, "/v1/videos", nil), wire.VideoCreate, "unary")
		s.failMediaOutcome(xPre, pre, kernel.NewAttemptFailure(kernel.AttemptFailureSpec{Class: kernel.ClassUpstreamServer}))
		if pre.Header().Get("X-Olp-Attempts") != "" {
			t.Errorf("pre-dispatch unexpectedly emitted X-Olp-Attempts = %q", pre.Header().Get("X-Olp-Attempts"))
		}

		post := httptest.NewRecorder()
		xPost := gw.Entry.SessionCall(post, httptest.NewRequest(http.MethodPost, "/v1/videos", nil), wire.VideoCreate, "unary")
		xPost.Accounting.NoteAttempt(events.AttemptFact{Ordinal: 1, VendorID: "openai", UpstreamModel: "sora-2"})
		s.failMediaOutcome(xPost, post, kernel.NewAttemptFailure(kernel.AttemptFailureSpec{Class: kernel.ClassUpstreamServer}))
		if post.Header().Get("X-Olp-Attempts") != "1" || post.Header().Get("X-Olp-Overhead-Duration-Ms") == "" {
			t.Errorf("post-attempt missing telemetry headers: %v", post.Header())
		}
	})
}
