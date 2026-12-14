package gateway_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/connectors"
	connectortransport "github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	surfacemedia "github.com/tyk-swe/olp/internal/gateway/surface/media"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness/golden"
	"github.com/tyk-swe/olp/tests/harness/money"
	"github.com/tyk-swe/olp/tests/harness/upstream"
)

const (
	mediaGolden       = "testdata/media.golden.json"
	onePixelPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAEklEQVR4nAAFAPr/AgAAAAADAAAPAANCp/UOAAAAAElFTkSuQmCC"
)

type mediaReply struct {
	status      int
	contentType string
	body        string
}

type mediaFile struct {
	field, name, contentType string
	content                  []byte
}

type mediaCase struct {
	name              string
	model             string
	provider          func(*routing.Provider)
	route             func(*routing.Route)
	operation         media.Operation
	mode              string
	path              string
	json              string
	fields            [][2]string
	files             []mediaFile
	replies           []mediaReply
	fallbackReplies   []mediaReply
	failWriteDeadline bool
}

type mediaDeadlineFailure struct{ http.ResponseWriter }

func (w mediaDeadlineFailure) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (mediaDeadlineFailure) SetWriteDeadline(time.Time) error { return io.ErrClosedPipe }

type mediaReadDeadlineWriter struct{ *httptest.ResponseRecorder }

func (mediaReadDeadlineWriter) SetReadDeadline(time.Time) error { return nil }

type mediaTerminalSink func(events.Envelope)

func (s mediaTerminalSink) Terminal(env events.Envelope) { s(env) }

type mediaVideoRows struct {
	jobs.Querier
	videoID string
	keyID   string
}

type mediaRow func(...any) error

func (r mediaRow) Scan(dest ...any) error { return r(dest...) }

func (q mediaVideoRows) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	switch args[0] {
	case q.videoID:
		return mediaRow(func(dest ...any) error {
			*dest[0].(*string) = q.videoID
			*dest[2].(*string) = q.keyID
			*dest[7].(*string) = routeSlug
			*dest[11].(*jobs.Lifecycle) = jobs.Active
			return nil
		})
	case routeSlug:
		return mediaRow(func(dest ...any) error {
			*dest[1].(*[]byte) = []byte(`{"mode":"transformed"}`)
			return nil
		})
	default:
		return mediaRow(func(...any) error { return pgx.ErrNoRows })
	}
}

func TestMediaRefusalInferenceCapacity(t *testing.T) {
	t.Parallel()
	const (
		videoID   = "ef8dca4c-206a-448f-8903-aa8a07d139d1"
		refusalID = "media-refusal"
		formType  = "multipart/form-data; boundary=empty"
		emptyForm = "--empty--\r\n"
	)
	for _, tc := range []struct {
		name, method, path, contentType, body string
		status, concurrentStatus              int
		errorCode                             string
		family                                wire.Format
	}{
		{"JSON read", http.MethodPost, "/v1/images/generations", "application/octet-stream", "{", http.StatusUnsupportedMediaType, http.StatusUnsupportedMediaType, "unsupported_media_type", wire.ImageGeneration},
		{"JSON decode", http.MethodPost, "/v1/images/generations", "application/json", "{", http.StatusBadRequest, http.StatusUnsupportedMediaType, "", wire.ImageGeneration},
		{"multipart parse", http.MethodPost, "/v1/images/edits", "multipart/form-data", "", http.StatusBadRequest, http.StatusUnsupportedMediaType, "", wire.ImageEdit},
		{"multipart decode", http.MethodPost, "/v1/images/edits", formType, emptyForm, http.StatusBadRequest, http.StatusUnsupportedMediaType, "", wire.ImageEdit},
		{"video create decode", http.MethodPost, "/v1/videos", formType, emptyForm, http.StatusBadRequest, http.StatusUnsupportedMediaType, "", wire.VideoCreate},
		{"video key admission", http.MethodGet, "/v1/videos/" + videoID, "", "", http.StatusServiceUnavailable, http.StatusServiceUnavailable, "distributed_limits_unavailable", wire.VideoGet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			probe := func(want int) {
				t.Helper()
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/images/generations", nil)
				req.Header.Set("Content-Type", "application/octet-stream")
				req.Header.Set("Authorization", "Bearer "+fullKey)
				resp := mediaReadDeadlineWriter{httptest.NewRecorder()}
				mux.ServeHTTP(resp, req)
				if resp.Code != want {
					t.Errorf("competing request = %d, want %d: %s", resp.Code, want, resp.Body)
				}
			}
			authority := keyauthority.Authority{
				ID: "media-key", Policy: keyauthority.KeyPolicy{Scopes: []string{"inference"}, RequestsPerMinute: new(int64(1))},
			}
			var reported []string
			sink := mediaTerminalSink(func(env events.Envelope) {
				if env.RequestID == refusalID {
					reported = append(reported, env.Operation)
					probe(tc.concurrentStatus)
				}
			})
			deps := kernel.Options{
				Runtime: &surfaceRuntime{keys: map[string]keyauthority.Authority{fullKey: authority}},
				Egress:  &egress.Policy{}, Log: slog.New(slog.DiscardHandler), Sink: sink,
				Getenv: func(string) string { return "" },
			}
			gw := kernel.New(deps, kernel.Config{MaxInFlight: 1, MaxBodyBytes: 1024, MaxMediaBodyBytes: 1024})
			surfacemedia.Register(surfacemedia.Dependencies{
				Entry: gw.Entry, Plan: gw.Plan, Execute: gw.Execute,
				Settle: gw.Settle, ResolveSlotSecrets: gw.Services.ResolveSlotSecrets, Log: gw.Services.Log,
			}, resourcehttp.New(resourcehttp.Dependencies{
				Entry: gw.Entry, Settle: gw.Settle, Retained: gw.Retained,
				Log: gw.Services.Log,
			}, nil, staging.NewAdmission(2048)), mux, &surfacemedia.Deps{Store: jobs.NewStore(mediaVideoRows{videoID: videoID, keyID: authority.ID})}, nil, nil)
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("X-Request-Id", refusalID)
			resp := mediaReadDeadlineWriter{httptest.NewRecorder()}
			mux.ServeHTTP(resp, req)
			if resp.Code != tc.status || !strings.Contains(resp.Body.String(), tc.errorCode) {
				t.Fatalf("media refusal = %d, want %d with code %q: %s", resp.Code, tc.status, tc.errorCode, resp.Body)
			}
			if !slices.Equal(reported, []string{tc.family.Operation()}) {
				t.Fatalf("refusal operations %v, want %s once", reported, tc.family.Operation())
			}
			probe(http.StatusUnsupportedMediaType)
		})
	}
}

type mediaRecord struct {
	Upstream    []upstream.Request `json:"upstream"`
	Status      int                `json:"status"`
	ContentType string             `json:"content_type"`
	Body        any                `json:"body"`
	Operation   string             `json:"operation"`
	Usage       any                `json:"usage,omitempty"`
	Attempts    []recordedAttempt  `json:"attempts"`
	Cost        string             `json:"cost,omitempty"`
	Holds       []money.Hold       `json:"holds,omitempty"`
}

func scriptedMedia(t *testing.T, replies []mediaReply, upstreamURL func() string) (http.HandlerFunc, func() []upstream.Request) {
	var mu sync.Mutex
	var seen []upstream.Request
	return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, upstream.RecordRequest(t, r, upstreamURL()))
			n := len(seen)
			mu.Unlock()
			if n > len(replies) {
				http.Error(w, "unscripted upstream request", http.StatusTeapot)
				return
			}
			reply := replies[n-1]
			w.Header().Set("Content-Type", reply.contentType)
			w.WriteHeader(reply.status)
			_, _ = io.WriteString(w, strings.ReplaceAll(reply.body, "{upstream}", upstreamURL()))
		}, func() []upstream.Request {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(seen)
		}
}

func runMediaCase(t *testing.T, tc mediaCase) mediaRecord {
	t.Helper()
	h := newSurfaceHarness(t, false)
	h.rt.keys[fullKey] = h.ledger.Budget(h.rt.keys[fullKey])
	mode := tc.mode
	if mode == "" {
		mode = "unary"
	}
	h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
		model := a.Capabilities[0].Model
		if tc.model != "" {
			model = tc.model
		}
		a.Capabilities = []routing.Capability{{Model: model, Operation: string(tc.operation), Surface: "openai", Mode: mode}}
		if tc.provider != nil {
			tc.provider(&a)
		}
		snapshot.Providers[a.ID] = a
		route := snapshot.Routes[routeSlug]
		route.Operations = []string{string(tc.operation)}
		if len(tc.fallbackReplies) > 0 {
			b.Capabilities = []routing.Capability{{Model: modelB, Operation: string(tc.operation), Surface: "openai", Mode: mode}}
			snapshot.Providers[b.ID] = b
			fallback := routing.Route{
				ID: b.ID, RoutingID: b.ID, Slug: "backup-media", Operations: route.Operations,
				Targets: route.Targets[1:], MaxAttempts: 1, OverallTimeout: route.OverallTimeout,
				Fidelity: route.Fidelity,
			}
			snapshot.Routes[fallback.Slug] = fallback
			route.Fallbacks = []routing.Fallback{{Route: fallback.Slug, On: []string{routing.FallbackContentFilter}}}
		}
		route.Targets = route.Targets[:1]
		route.Targets[0].ProviderModel = model
		if tc.route != nil {
			tc.route(&route)
		}
		snapshot.Routes[routeSlug] = route
		h.ledger.Cap(snapshot, routeSlug)
		h.rt.inputs = money.Inputs(t, snapshot, money.Operations...)
	})
	handler, seen := scriptedMedia(t, tc.replies, func() string { return h.upstream.URL })
	h.mock.answer("a", handler)
	fallback, fallbackSeen := scriptedMedia(t, tc.fallbackReplies, func() string { return h.upstream.URL })
	h.mock.answer("b", fallback)

	targetURL := h.server.URL
	returned := h.returned
	if tc.failWriteDeadline {
		mux := http.NewServeMux()
		mediaDeps := surfacemedia.Deps{Transport: transport.New(transport.Deps{
			Client: h.gateway.Services.Egress.Client(kernel.UpstreamHeaderTimeout),
			Auth:   connectortransport.NewAuth(h.gateway.Services.Egress, func(string) string { return "" }),
			Egress: h.gateway.Services.Egress, Spool: h.stores.Staging, MaxResponseBytes: 1 << 20,
			Log:  slog.New(slog.DiscardHandler),
			Wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		})}
		gateway.Register(h.gateway, mux, h.stores, &mediaDeps, nil)
		done := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { done <- struct{}{} }()
			mux.ServeHTTP(mediaDeadlineFailure{w}, r)
		}))
		t.Cleanup(srv.Close)
		targetURL = srv.URL
		returned = done
	}

	var body bytes.Buffer
	contentType := "application/json"
	if tc.json != "" {
		body.WriteString(strings.ReplaceAll(tc.json, "{route}", routeSlug))
	} else {
		form := multipart.NewWriter(&body)
		if err := form.WriteField("model", routeSlug); err != nil {
			t.Fatal(err)
		}
		for _, field := range tc.fields {
			if err := form.WriteField(field[0], field[1]); err != nil {
				t.Fatal(err)
			}
		}
		for _, file := range tc.files {
			header := textproto.MIMEHeader{}
			header.Set("Content-Disposition", `form-data; name="`+file.field+`"; filename="`+file.name+`"`)
			header.Set("Content-Type", file.contentType)
			part, err := form.CreatePart(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(file.content); err != nil {
				t.Fatal(err)
			}
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		contentType = form.FormDataContentType()
	}
	started := time.Now()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, targetURL+tc.path, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fullKey)
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	<-returned
	record := mediaRecord{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Cost: resp.Header.Get(money.CostHeader)}
	switch mediaType, _, _ := mime.ParseMediaType(record.ContentType); {
	case mediaType == "application/json":
		var parsed map[string]any
		if json.Unmarshal(raw, &parsed) != nil {
			t.Fatalf("client body is not a JSON object: %s", raw)
		}
		if created, ok := parsed["created"].(float64); ok && int64(created) >= started.Unix() {
			parsed["created"] = "{now}"
		}
		encoded, err := json.Marshal(parsed)
		if err != nil {
			t.Fatal(err)
		}
		normalized, _ := upstream.NormalizeJSON(encoded, h.upstream.URL)
		record.Body = normalized
	case strings.HasPrefix(mediaType, "text/"):
		record.Body = strings.ReplaceAll(string(raw), h.upstream.URL, "{upstream}")
	default:
		record.Body = upstream.Digest(raw)
	}
	h.sink.mu.Lock()
	if len(h.sink.envs) == 0 {
		h.sink.mu.Unlock()
		t.Fatal("expected a terminal envelope")
	}
	envelope := h.sink.envs[len(h.sink.envs)-1]
	h.sink.mu.Unlock()
	record.Upstream, record.Operation = slices.Concat(seen(), fallbackSeen()), envelope.Operation
	if envelope.Usage != nil {
		record.Usage = envelope.Usage
	}
	for _, attempt := range envelope.Attempts {
		recorded := recordedAttempt{Mode: attempt.Mode, Status: attempt.Status, Class: attempt.Class, Committed: attempt.Committed, Price: money.AttemptPrice(envelope.Operation, &attempt)}
		if attempt.Usage != nil {
			recorded.Usage = attempt.Usage
		}
		record.Attempts = append(record.Attempts, recorded)
	}
	record.Holds = h.ledger.Drain()
	return record
}

func mediaVendor(kind connectors.Kind, vendorID string) func(*routing.Provider) {
	return func(p *routing.Provider) {
		p.Kind, p.VendorID = kind, vendorID
		if kind == connectors.KindGemini {
			p.ProfileID, p.ProfileRevision = "gemini-generation", connectors.ProfileRevision
		}
	}
}

func mediaReplyOK(contentType, body string) []mediaReply {
	return []mediaReply{{status: http.StatusOK, contentType: contentType, body: body}}
}

func mediaCases(t *testing.T) []mediaCase {
	pixel, err := base64.StdEncoding.DecodeString(onePixelPNGBase64)
	if err != nil {
		t.Fatal(err)
	}
	audio := media.SilentWAV(10)
	image := mediaFile{"image", "pixel.png", "image/png", pixel}
	mask := mediaFile{"mask", "mask.png", "image/png", pixel}
	wav := mediaFile{"file", "silence.wav", "audio/wav", audio}
	openAIImage := `{"created":1,"data":[{"b64_json":"` + onePixelPNGBase64 + `"}],"usage":{"input_tokens":5,"output_tokens":7,"total_tokens":12,"input_tokens_details":{"text_tokens":5,"image_tokens":0}}}`
	transcript := `{"text":"hello there","usage":{"type":"duration","seconds":1.5}}`
	return []mediaCase{
		{name: "openai image generation", operation: media.OpImageGeneration, path: "/v1/images/generations",
			json:    `{"model":"{route}","prompt":"a red fox","n":1,"size":"1024x1024","quality":"high","response_format":"b64_json","user":"u-1","vendor_flag":true}`,
			replies: mediaReplyOK("application/json", openAIImage)},
		{name: "openai image generation stream", operation: media.OpImageGeneration, mode: "streaming", path: "/v1/images/generations",
			json:    `{"model":"{route}","prompt":"a red fox","stream":true,"partial_images":1}`,
			replies: mediaReplyOK("text/event-stream", "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\""+onePixelPNGBase64+"\",\"usage\":{\"input_tokens\":5,\"output_tokens\":7,\"total_tokens\":12}}\n\n")},
		{name: "openai image edit", operation: media.OpImageEdit, path: "/v1/images/edits",
			fields: [][2]string{{"prompt", "add a hat"}, {"n", "1"}, {"input_fidelity", "high"}}, files: []mediaFile{image, mask},
			replies: mediaReplyOK("application/json", openAIImage)},
		{name: "openai image variation", operation: media.OpImageVariation, path: "/v1/images/variations",
			fields: [][2]string{{"n", "2"}, {"size", "256x256"}, {"response_format", "url"}}, files: []mediaFile{image},
			replies: mediaReplyOK("application/json", `{"created":1,"data":[{"url":"https://cdn.example.test/1.png"},{"url":"https://cdn.example.test/2.png"}]}`)},
		{name: "openai speech", operation: media.OpSpeech, path: "/v1/audio/speech",
			json:    `{"model":"{route}","input":"hello there","voice":"alloy","response_format":"mp3","speed":1.25,"instructions":"cheerful"}`,
			replies: mediaReplyOK("audio/mpeg", "ID3-fake-mp3")},
		{name: "openai speech stream", operation: media.OpSpeech, mode: "streaming", path: "/v1/audio/speech",
			json:    `{"model":"{route}","input":"hello","voice":"alloy","stream_format":"sse"}`,
			replies: mediaReplyOK("text/event-stream", "data: {\"type\":\"speech.audio.delta\",\"audio\":\"AAAA\"}\n\ndata: {\"type\":\"speech.audio.done\",\"usage\":{\"input_tokens\":3,\"output_tokens\":9,\"total_tokens\":12}}\n\n")},
		{name: "openai transcription json", operation: media.OpTranscription, path: "/v1/audio/transcriptions",
			fields: [][2]string{{"language", "en"}, {"prompt", "names: Ada"}, {"temperature", "0.2"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("application/json", transcript)},
		{name: "openai transcription chunking auto", operation: media.OpTranscription, path: "/v1/audio/transcriptions",
			fields: [][2]string{{"chunking_strategy", "auto"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("application/json", transcript)},
		{name: "profiled transcription chunking default", operation: media.OpTranscription, path: "/v1/audio/transcriptions",
			provider: func(p *routing.Provider) {
				p.ProfileID, p.ProfileRevision = "compatible-chat", connectors.ProfileRevision
				p.OperationDefaults = map[string]connectors.DefaultSet{string(media.OpTranscription): {Dialect: "direct-compatible/transcription", Values: map[string]json.RawMessage{"chunking_strategy": json.RawMessage(`"auto"`)}}}
			},
			files:   []mediaFile{wav},
			replies: mediaReplyOK("application/json", transcript)},
		{name: "openai transcription verbose", operation: media.OpTranscription, path: "/v1/audio/transcriptions",
			fields: [][2]string{{"response_format", "verbose_json"}, {"timestamp_granularities[]", "word"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("application/json", `{"task":"transcribe","language":"english","duration":1.5,"text":"hello there","words":[{"word":"hello","start":0,"end":0.5},{"word":"there","start":0.6,"end":1.1}]}`)},
		{name: "openai transcription text", operation: media.OpTranscription, path: "/v1/audio/transcriptions",
			fields: [][2]string{{"response_format", "text"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("text/plain", "hello there\n")},
		{name: "openai transcription stream", operation: media.OpTranscription, mode: "streaming", path: "/v1/audio/transcriptions",
			fields: [][2]string{{"stream", "true"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("text/event-stream", "data: {\"type\":\"transcript.text.delta\",\"delta\":\"hello\"}\n\ndata: {\"type\":\"transcript.text.done\",\"text\":\"hello\",\"usage\":{\"type\":\"tokens\",\"input_tokens\":4,\"output_tokens\":2,\"total_tokens\":6}}\n\n")},
		{name: "openai translation", operation: media.OpTranslation, path: "/v1/audio/translations",
			fields: [][2]string{{"prompt", "names: Ada"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("application/json", `{"text":"hello there"}`)},
		{name: "openai upstream rate limit", operation: media.OpImageGeneration, path: "/v1/images/generations",
			json:    `{"model":"{route}","prompt":"a red fox"}`,
			replies: []mediaReply{{status: http.StatusTooManyRequests, contentType: "application/json", body: `{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit_exceeded"}}`}}},
		{name: "profiled defaults", operation: media.OpImageGeneration, path: "/v1/images/generations",
			provider: func(p *routing.Provider) {
				p.ProfileID, p.ProfileRevision = "compatible-chat", connectors.ProfileRevision
				p.OperationDefaults = map[string]connectors.DefaultSet{string(media.OpImageGeneration): {Dialect: "direct-compatible/image_generation", Values: map[string]json.RawMessage{"quality": json.RawMessage(`"low"`), "size": json.RawMessage(`"512x512"`)}}}
			},
			json:    `{"model":"{route}","prompt":"a red fox","size":"1024x1024"}`,
			replies: mediaReplyOK("application/json", openAIImage)},
		{name: "strict image generation", operation: media.OpImageGeneration, path: "/v1/images/generations",
			provider: func(p *routing.Provider) {
				p.ProfileID, p.ProfileRevision = "compatible-chat", connectors.ProfileRevision
			},
			route:   func(r *routing.Route) { r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict} },
			json:    `{"model":"{route}","prompt":"a red fox","size":"1024x1024","vendor_flag":true}`,
			replies: mediaReplyOK("application/json", openAIImage)},
		{name: "xai image generation", operation: media.OpImageGeneration, path: "/v1/images/generations", provider: mediaVendor("openai_compatible", "xai"),
			json:    `{"model":"{route}","prompt":"a red fox","n":2,"size":"1792x1024","response_format":"b64_json"}`,
			replies: mediaReplyOK("application/json", `{"data":[{"b64_json":"`+onePixelPNGBase64+`"},{"b64_json":"`+onePixelPNGBase64+`"}]}`)},
		{name: "groq transcription", operation: media.OpTranscription, path: "/v1/audio/transcriptions", provider: mediaVendor("openai_compatible", "groq"),
			fields: [][2]string{{"language", "en"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("application/json", `{"text":"hello there","x_groq":{"id":"req_1"}}`)},
		{name: "groq translation", operation: media.OpTranslation, path: "/v1/audio/translations", provider: mediaVendor("openai_compatible", "groq"),
			files: []mediaFile{wav}, replies: mediaReplyOK("application/json", `{"text":"hello there"}`)},
		{name: "elevenlabs speech", operation: media.OpSpeech, path: "/v1/audio/speech", provider: mediaVendor("openai_compatible", "elevenlabs"),
			json:    `{"model":"{route}","input":"hello there","voice":"voice-1","response_format":"mp3","speed":1.1}`,
			replies: mediaReplyOK("audio/mpeg", "ID3-fake-mp3")},
		{name: "elevenlabs transcription", operation: media.OpTranscription, path: "/v1/audio/transcriptions", provider: mediaVendor("openai_compatible", "elevenlabs"),
			fields: [][2]string{{"response_format", "verbose_json"}, {"language", "en"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("application/json", `{"language_code":"en","text":"hello there","words":[{"text":"hello","start":0,"end":0.5,"type":"word"},{"text":" ","start":0.5,"end":0.6,"type":"spacing"},{"text":"there","start":0.6,"end":1.1,"type":"word"}]}`)},
		{name: "deepgram speech", model: "aura-2-thalia-en", operation: media.OpSpeech, path: "/v1/audio/speech", provider: mediaVendor("openai_compatible", "deepgram"),
			json:    `{"model":"{route}","input":"hello there","voice":"thalia","response_format":"wav"}`,
			replies: []mediaReply{{status: http.StatusOK, contentType: "audio/wav", body: string(audio)}}},
		{name: "deepgram transcription", operation: media.OpTranscription, path: "/v1/audio/transcriptions", provider: mediaVendor("openai_compatible", "deepgram"),
			fields: [][2]string{{"response_format", "verbose_json"}, {"language", "en"}}, files: []mediaFile{wav},
			replies: mediaReplyOK("application/json", `{"metadata":{"duration":1.5},"results":{"channels":[{"detected_language":"en","alternatives":[{"transcript":"hello there","words":[{"word":"hello","start":0,"end":0.5},{"word":"there","start":0.6,"end":1.1}]}]}]}}`)},
		{name: "assemblyai transcription", operation: media.OpTranscription, path: "/v1/audio/transcriptions", provider: mediaVendor("openai_compatible", "assemblyai"),
			fields: [][2]string{{"language", "en"}}, files: []mediaFile{wav},
			replies: []mediaReply{
				{http.StatusOK, "application/json", `{"upload_url":"https://cdn.assemblyai.com/upload/abc"}`},
				{http.StatusOK, "application/json", `{"id":"tr_1","status":"queued"}`},
				{http.StatusOK, "application/json", `{"id":"tr_1","status":"completed","text":"hello there","language_code":"en","audio_duration":1.5,"words":[{"text":"hello","start":0,"end":500}]}`},
				{http.StatusOK, "application/json", `{"id":"tr_1","status":"completed"}`},
			}},
		{name: "stability image generation", model: "stable-image-core", operation: media.OpImageGeneration, path: "/v1/images/generations", provider: mediaVendor("openai_compatible", "stability"),
			json:    `{"model":"{route}","prompt":"a red fox","size":"1024x1024","output_format":"png"}`,
			replies: mediaReplyOK("application/json", `{"image":"`+onePixelPNGBase64+`","finish_reason":"SUCCESS","seed":1}`)},
		{name: "stability image edit", model: "stable-image-inpaint", operation: media.OpImageEdit, path: "/v1/images/edits", provider: mediaVendor("openai_compatible", "stability"),
			fields: [][2]string{{"prompt", "add a hat"}}, files: []mediaFile{image, mask},
			replies: mediaReplyOK("application/json", `{"image":"`+onePixelPNGBase64+`","finish_reason":"SUCCESS","seed":1}`)},
		{name: "recraft image generation", operation: media.OpImageGeneration, path: "/v1/images/generations", provider: mediaVendor("openai_compatible", "recraft"),
			json:    `{"model":"{route}","prompt":"a red fox","n":1,"size":"1024x1024","response_format":"b64_json"}`,
			replies: mediaReplyOK("application/json", `{"created":1,"data":[{"b64_json":"`+onePixelPNGBase64+`"}]}`)},
		{name: "bfl image generation", model: "flux-pro-1.1", operation: media.OpImageGeneration, path: "/v1/images/generations", provider: mediaVendor("openai_compatible", "bfl"),
			json: `{"model":"{route}","prompt":"a red fox","size":"1024x768","output_format":"png","response_format":"b64_json"}`,
			replies: []mediaReply{
				{http.StatusOK, "application/json", `{"id":"job-1","polling_url":"{upstream}/a/poll/job-1"}`},
				{http.StatusOK, "application/json", `{"status":"Ready","result":{"sample":"{upstream}/a/sample.png"}}`},
				{http.StatusOK, "image/png", string(pixel)},
			}},
		{name: "bfl refuses image count", operation: media.OpImageGeneration, path: "/v1/images/generations", provider: mediaVendor("openai_compatible", "bfl"),
			json: `{"model":"{route}","prompt":"a red fox","n":2}`},
		{name: "gemini image generation", operation: media.OpImageGeneration, path: "/v1/images/generations", provider: mediaVendor("gemini", "google"),
			json:    `{"model":"{route}","prompt":"a red fox","size":"1024x1024","response_format":"b64_json"}`,
			replies: mediaReplyOK("application/json", `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"`+onePixelPNGBase64+`"}}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":9,"totalTokenCount":13,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":9}]}}`)},
		{name: "gemini speech", operation: media.OpSpeech, path: "/v1/audio/speech", provider: mediaVendor("gemini", "google"),
			json:    `{"model":"{route}","input":"hello there","voice":"Kore","response_format":"wav"}`,
			replies: mediaReplyOK("application/json", `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/L16;codec=pcm;rate=24000","data":"AAAAAA=="}}]}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":5,"totalTokenCount":8}}`)},
		// Thought tokens bill as output, https://ai.google.dev/gemini-api/docs/pricing, accessed 2026-11-28.
		{name: "gemini transcription", operation: media.OpTranscription, path: "/v1/audio/transcriptions", provider: mediaVendor("gemini", "google"),
			files: []mediaFile{wav}, replies: mediaReplyOK("application/json", `{"candidates":[{"content":{"parts":[{"text":"hello there"}]}}],"usageMetadata":{"promptTokenCount":30,"cachedContentTokenCount":20,"candidatesTokenCount":3,"thoughtsTokenCount":6,"totalTokenCount":39}}`)},
	}
}

func TestMediaUpstreamGolden(t *testing.T) {
	var cases []golden.Case
	for _, tc := range mediaCases(t) {
		cases = append(cases, golden.Case{Name: tc.name, Run: func(t *testing.T) any { return runMediaCase(t, tc) }})
	}
	golden.CheckIndented(t, mediaGolden, cases)
}

func TestUnarySpeechWriteDeadlineFailureKeepsAttemptUncommitted(t *testing.T) {
	t.Parallel()
	got := runMediaCase(t, mediaCase{
		operation: media.OpSpeech, path: "/v1/audio/speech",
		json:              `{"model":"{route}","input":"hello","voice":"alloy","response_format":"mp3"}`,
		replies:           mediaReplyOK("audio/mpeg", "ID3-fake-mp3"),
		failWriteDeadline: true,
	})
	if got.Status != http.StatusInternalServerError || len(got.Attempts) != 1 {
		t.Fatalf("expected a delivery failure after one upstream attempt: %+v", got)
	}
	if attempt := got.Attempts[0]; attempt.Status != http.StatusOK || attempt.Class != kernel.ClassSuccess || attempt.Committed {
		t.Fatalf("unexpected attempt evidence: %+v", attempt)
	}
}

func TestMediaStreamingSelector(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode, format, contentType, reply, provider string
	}{
		{"streaming", "sse", "text/event-stream", "data: {\"type\":\"speech.audio.delta\",\"audio\":\"AAAA\"}\n\ndata: {\"type\":\"speech.audio.done\",\"usage\":{\"input_tokens\":3,\"output_tokens\":9,\"total_tokens\":12}}\n\n", "a"},
		{"unary", "audio", "audio/mpeg", "ID3-fake-mp3", "b"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			h := newSurfaceHarness(t, false)
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				for _, provider := range []routing.Provider{a, b} {
					provider.Capabilities = []routing.Capability{
						{Model: provider.Capabilities[0].Model, Operation: string(media.OpSpeech), Surface: "openai", Mode: "unary"},
						{Model: provider.Capabilities[0].Model, Operation: string(media.OpSpeech), Surface: "openai", Mode: "streaming"},
					}
					snapshot.Providers[provider.ID] = provider
				}
				route := snapshot.Routes[routeSlug]
				route.Operations = []string{string(media.OpSpeech)}
				route.Targets[0].Tags, route.Targets[1].Tags = []string{"stream"}, []string{"unary"}
				route.Selectors = []routing.Selector{
					{ID: "stream", When: routing.Predicate{Streaming: new(true)}, Tags: []string{"stream"}},
					{ID: "unary", When: routing.Predicate{Streaming: new(false)}, Tags: []string{"unary"}},
				}
				snapshot.Routes[routeSlug] = route
			})
			handler, _ := scriptedMedia(t, mediaReplyOK(tc.contentType, tc.reply), func() string { return h.upstream.URL })
			h.mock.answer("a", handler)
			h.mock.answer("b", handler)
			body := fmt.Appendf(nil, `{"model":%q,"input":"hello","voice":"alloy","stream_format":%q}`, routeSlug, tc.format)
			response := h.do(t.Context(), http.MethodPost, "/v1/audio/speech", fullKey, body, nil)
			defer func() { _ = response.Body.Close() }()
			got := h.record(t, response)
			if got.Status != http.StatusOK || got.Upstream != 1 || h.mock.count(tc.provider) != 1 {
				t.Fatalf("speech returned HTTP %d, calls a=%d b=%d, want only %s: %s", got.Status, h.mock.count("a"), h.mock.count("b"), tc.provider, got.Body)
			}
		})
	}
}

func TestSpeechStreamTimeouts(t *testing.T) {
	t.Parallel()
	const (
		targetTimeout = 250 * time.Millisecond
		deltaType     = "speech.audio.delta"
		terminalType  = "speech.audio.done"
	)
	for _, tc := range []struct {
		name, class             string
		target, route, interval time.Duration
		deltas                  int
		wantError               bool
	}{
		{"active past target timeout", kernel.ClassSuccess, targetTimeout, 2 * time.Second, targetTimeout / 5, 11, false},
		{"idle after first frame", kernel.ClassTimeout, targetTimeout, 2 * time.Second, 2 * targetTimeout, 1, true},
		{"active at route deadline", kernel.ClassTimeout, 2 * time.Second, targetTimeout, targetTimeout / 5, 11, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSurfaceHarness(t, false)
			h.republish(func(snapshot *routing.Snapshot, a, _ routing.Provider) {
				a.Capabilities = []routing.Capability{{Model: modelA, Operation: string(media.OpSpeech), Surface: "openai", Mode: "streaming"}}
				snapshot.Providers[a.ID] = a
				route := snapshot.Routes[routeSlug]
				route.Operations = []string{string(media.OpSpeech)}
				route.OverallTimeout = tc.route.Milliseconds()
				route.Targets = route.Targets[:1]
				route.Targets[0].Timeout = tc.target.Milliseconds()
				snapshot.Routes[routeSlug] = route
			})
			h.mock.answer("a", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				controller := http.NewResponseController(w)
				for range tc.deltas {
					if _, err := fmt.Fprintf(w, "data: {\"type\":%q,\"audio\":\"AAAA\"}\n\n", deltaType); err != nil || controller.Flush() != nil {
						return
					}
					select {
					case <-r.Context().Done():
						return
					case <-time.After(tc.interval):
					}
				}
				_, _ = fmt.Fprintf(w, "data: {\"type\":%q,\"usage\":{\"input_tokens\":3,\"output_tokens\":9,\"total_tokens\":12}}\n\n", terminalType)
			})
			request := fmt.Appendf(nil, `{"model":%q,"input":"hello","voice":"alloy","stream_format":"sse"}`, routeSlug)
			response := h.do(t.Context(), http.MethodPost, "/v1/audio/speech", fullKey, request, nil)
			defer func() { _ = response.Body.Close() }()
			got := h.record(t, response)
			body := fmt.Sprint(got.Body)
			if got.Status != http.StatusOK || !strings.Contains(body, deltaType) || strings.Contains(body, terminalType) != (tc.class == kernel.ClassSuccess) {
				t.Fatalf("speech stream returned HTTP %d\n%s", got.Status, body)
			}
			if strings.Contains(body, `"error":`) != tc.wantError {
				t.Fatalf("expected in-band error = %t, got %s", tc.wantError, body)
			}
			if len(got.Envelopes) != 1 || len(got.Envelopes[0].Attempts) != 1 {
				t.Fatalf("expected one speech attempt, got %+v", got.Envelopes)
			}
			if attempt := got.Envelopes[0].Attempts[0]; attempt.Class != tc.class || !attempt.Committed {
				t.Fatalf("expected a committed %s attempt, got %+v", tc.class, attempt)
			}
		})
	}
}

func TestVideoReadReplyRequiresRequestedIdentity(t *testing.T) {
	t.Parallel()
	const requestedID = "job-requested"
	for _, tc := range []struct {
		name, vendor, response string
	}{
		{name: "compatible", response: `{"id":%q,"object":"video","status":"queued"}`},
		{name: "runway", vendor: "runway", response: `{"id":%q,"status":"PENDING"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, failure := media.EncodeJob(media.VideoGet{ID: requestedID}, connectors.Config{VendorID: tc.vendor})
			if failure != nil {
				t.Fatal(failure)
			}
			reply := call.Response.(media.VideoJobReply)
			result, failure := reply.Video(fmt.Appendf(nil, tc.response, requestedID))
			if failure != nil || result == nil || result.ID != requestedID {
				t.Fatalf("matching reply = %+v, %v", result, failure)
			}
			for _, id := range []string{"job-unexpected", ""} {
				result, failure := reply.Video(fmt.Appendf(nil, tc.response, id))
				if result != nil || failure == nil || failure.Status != http.StatusBadGateway || failure.Code != "provider_protocol_error" {
					t.Errorf("expected a protocol error for ID %q, got %+v, %+v", id, result, failure)
				}
			}
		})
	}
}

func TestModeratedImageUsesContentFilterFallback(t *testing.T) {
	t.Parallel()
	for _, fallback := range []bool{false, true} {
		t.Run(strconv.FormatBool(fallback), func(t *testing.T) {
			t.Parallel()
			tc := mediaCase{
				model: "flux-pro-1.1", operation: media.OpImageGeneration, path: "/v1/images/generations",
				provider: mediaVendor("openai_compatible", "bfl"),
				json:     `{"model":"{route}","prompt":"a red fox","size":"1024x768","output_format":"png","response_format":"b64_json"}`,
				replies: []mediaReply{
					{http.StatusOK, "application/json", `{"id":"job-1","polling_url":"{upstream}/a/poll/job-1"}`},
					{http.StatusOK, "application/json", `{"status":"Request Moderated"}`},
				},
			}
			if fallback {
				tc.fallbackReplies = mediaReplyOK("application/json", `{"created":1,"data":[{"b64_json":"`+onePixelPNGBase64+`"}]}`)
			}
			got := runMediaCase(t, tc)
			if len(got.Attempts) == 0 || got.Attempts[0].Class != "content_filter" || got.Attempts[0].Committed {
				t.Fatalf("moderation did not produce an uncommitted content filter attempt: %+v", got)
			}
			if fallback {
				if got.Status != http.StatusOK || len(got.Upstream) != 3 || len(got.Attempts) != 2 || got.Attempts[1].Class != kernel.ClassSuccess {
					t.Fatalf("content filter fallback did not serve the image: %+v", got)
				}
				return
			}
			body, ok := got.Body.(json.RawMessage)
			if got.Status != http.StatusBadRequest || !ok || !bytes.Contains(body, []byte(`"code":"content_filter"`)) {
				t.Fatalf("moderation did not produce the public content filter error: %+v", got)
			}
		})
	}
}

func TestEachKindOfMediaProviderFailureIsClassifiedAndOnlyAStartedStreamIsCommitted(t *testing.T) {
	t.Parallel()
	const (
		image  = `{"model":"{route}","prompt":"a red fox","size":"1024x1024"}`
		speech = `{"model":"{route}","input":"hello","voice":"alloy","stream_format":"sse"}`
		delta  = "data: {\"type\":\"speech.audio.delta\",\"audio\":\"AAAA\"}\n\n"
	)
	failed := func(status int) []mediaReply {
		return []mediaReply{{status, "application/json", `{"error":{"message":"refused"}}`}}
	}
	for _, tc := range []struct {
		name            string
		replies         []mediaReply
		strict, streams bool
		status          int
		code, class     string
		attemptStatus   int
		committed       bool
	}{
		{name: "rate limited", replies: failed(http.StatusTooManyRequests),
			status: http.StatusTooManyRequests, code: "upstream_rate_limit", class: "rate_limit", attemptStatus: http.StatusTooManyRequests},
		{name: "credential refused", replies: failed(http.StatusUnauthorized),
			status: http.StatusBadGateway, code: "upstream_authentication_failed", class: kernel.ClassCredential, attemptStatus: http.StatusUnauthorized},
		{name: "request rejected", replies: failed(http.StatusBadRequest),
			status: http.StatusBadRequest, code: "upstream_rejected", class: kernel.ClassUpstreamClient, attemptStatus: http.StatusBadRequest},
		{name: "provider error", replies: failed(http.StatusInternalServerError),
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", class: kernel.ClassAmbiguous, attemptStatus: http.StatusInternalServerError},
		{name: "unreadable reply", replies: mediaReplyOK("application/json", "not json"),
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", class: kernel.ClassAmbiguous},
		{name: "transformed reply without data", replies: mediaReplyOK("application/json", `{"created":1}`),
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", class: kernel.ClassAmbiguous},
		{name: "transformed reply with null data", replies: mediaReplyOK("application/json", `{"data":null}`),
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", class: kernel.ClassAmbiguous},
		{name: "transformed reply with empty data", replies: mediaReplyOK("application/json", `{"data":[]}`),
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", class: kernel.ClassAmbiguous},
		{name: "strict reply without the image", replies: mediaReplyOK("application/json", `{"created":1}`), strict: true,
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", class: kernel.ClassAmbiguous},
		{name: "strict reply with empty data", replies: mediaReplyOK("application/json", `{"data":[]}`), strict: true,
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", class: kernel.ClassAmbiguous},
		{name: "stream that never starts", replies: mediaReplyOK("text/event-stream", ""), streams: true,
			status: http.StatusBadGateway, code: "provider_protocol_error", class: kernel.ClassProtocol, attemptStatus: http.StatusOK},
		{name: "stream cut after its first frame", replies: mediaReplyOK("text/event-stream", delta), streams: true,
			status: http.StatusOK, code: "provider_protocol_error", class: kernel.ClassProtocol, attemptStatus: http.StatusOK, committed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			request := mediaCase{operation: media.OpImageGeneration, path: "/v1/images/generations", json: image, replies: tc.replies}
			if tc.strict {
				request.provider = func(p *routing.Provider) {
					p.ProfileID, p.ProfileRevision = "compatible-chat", connectors.ProfileRevision
				}
				request.route = func(r *routing.Route) { r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict} }
			}
			if tc.streams {
				request.operation, request.mode, request.path, request.json = media.OpSpeech, "streaming", "/v1/audio/speech", speech
			}
			got := runMediaCase(t, request)
			said := fmt.Sprint(got.Body)
			if raw, ok := got.Body.(json.RawMessage); ok {
				said = string(raw)
			}
			if got.Status != tc.status || !strings.Contains(said, `"code":"`+tc.code+`"`) {
				t.Fatalf("reply = %d %s, want %d with code %s", got.Status, said, tc.status, tc.code)
			}
			if tc.committed && !strings.HasPrefix(said, delta) {
				t.Fatalf("the frame the provider did send was not delivered: %s", said)
			}
			if len(got.Upstream) != 1 || len(got.Attempts) != 1 {
				t.Fatalf("expected one provider call and one attempt: %+v", got)
			}
			attempt := got.Attempts[0]
			if attempt.Class != tc.class || attempt.Status != tc.attemptStatus || attempt.Committed != tc.committed || attempt.Usage != nil {
				t.Fatalf("attempt = %+v, want class %s status %d committed %v without usage", attempt, tc.class, tc.attemptStatus, tc.committed)
			}
		})
	}
}

func TestMediaTranscriptUsesDefaultSubtitleFormat(t *testing.T) {
	t.Parallel()
	const subtitles = "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nhello\n"
	got := runMediaCase(t, mediaCase{
		operation: media.OpTranscription, path: "/v1/audio/transcriptions",
		provider: func(p *routing.Provider) {
			p.ProfileID, p.ProfileRevision = "compatible-chat", connectors.ProfileRevision
			p.OperationDefaults = map[string]connectors.DefaultSet{
				string(media.OpTranscription): {Dialect: "direct-compatible/transcription", Values: map[string]json.RawMessage{"response_format": json.RawMessage(`"vtt"`)}},
			}
		},
		files:   []mediaFile{{"file", "silence.wav", "audio/wav", media.SilentWAV(10)}},
		replies: mediaReplyOK("text/plain", subtitles),
	})
	if got.Status != http.StatusOK || got.ContentType != "text/vtt; charset=utf-8" || got.Body != subtitles {
		t.Fatalf("expected VTT, got %d %s %q", got.Status, got.ContentType, got.Body)
	}
}

func TestMediaTranscriptRequiresTextButAllowsSilence(t *testing.T) {
	t.Parallel()
	wav := mediaFile{"file", "silence.wav", "audio/wav", media.SilentWAV(10)}
	for _, endpoint := range []struct {
		operation media.Operation
		path      string
	}{
		{media.OpTranscription, "/v1/audio/transcriptions"},
		{media.OpTranslation, "/v1/audio/translations"},
	} {
		t.Run(string(endpoint.operation), func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				body   string
				status int
			}{
				{"missing text", `{}`, http.StatusBadGateway},
				{"null text", `{"text":null}`, http.StatusBadGateway},
				{"empty text", `{"text":""}`, http.StatusOK},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					got := runMediaCase(t, mediaCase{
						operation: endpoint.operation, path: endpoint.path, files: []mediaFile{wav},
						replies: mediaReplyOK("application/json", tc.body),
					})
					if got.Status != tc.status {
						t.Fatalf("reply = %d %s, want status %d", got.Status, got.Body, tc.status)
					}
					if tc.status == http.StatusOK && fmt.Sprintf("%s", got.Body) != tc.body {
						t.Fatalf("reply = %s, want %s", got.Body, tc.body)
					}
				})
			}
		})
	}
}

func TestTransformedMediaPreservesUsage(t *testing.T) {
	t.Parallel()
	h := newSurfaceHarness(t, false)
	h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
		for _, provider := range []routing.Provider{a, b} {
			provider.Capabilities = []routing.Capability{
				{Model: provider.Capabilities[0].Model, Operation: string(media.OpImageGeneration), Surface: "openai", Mode: "unary"},
				{Model: provider.Capabilities[0].Model, Operation: string(media.OpTranscription), Surface: "openai", Mode: "unary"},
			}
			snapshot.Providers[provider.ID] = provider
		}
		route := snapshot.Routes[routeSlug]
		route.Operations = []string{string(media.OpImageGeneration), string(media.OpTranscription)}
		snapshot.Routes[routeSlug] = route
	})

	for _, tc := range []struct {
		name, path, response string
	}{
		{"image breakdown", "/v1/images/generations", `{"created":1,"data":[{"url":"https://example.invalid/generated.png"}],"usage":{"input_tokens":7,"output_tokens":11,"total_tokens":18,"input_tokens_details":{"text_tokens":3,"image_tokens":4},"output_tokens_details":{"image_tokens":11},"extension":{"count":2}}}`},
		{"transcription tokens", "/v1/audio/transcriptions", `{"text":"fixture transcript","usage":{"type":"tokens","input_tokens":7,"output_tokens":11,"total_tokens":18,"input_token_details":{"text_tokens":3,"audio_tokens":4},"extension":{"count":2}}}`},
		{"transcription duration", "/v1/audio/transcriptions", `{"text":"fixture transcript","usage":{"type":"duration","seconds":3.5}}`},
		{"transcription without usage", "/v1/audio/transcriptions", `{"text":"fixture transcript"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.mock.answer("a", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.response)
			})
			var body bytes.Buffer
			contentType := "application/json"
			if tc.path == "/v1/audio/transcriptions" {
				form := multipart.NewWriter(&body)
				if err := form.WriteField("model", routeSlug); err != nil {
					t.Fatal(err)
				}
				file, err := form.CreateFormFile("file", "fixture.wav")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write(media.SilentWAV(10)); err != nil {
					t.Fatal(err)
				}
				if err := form.Close(); err != nil {
					t.Fatal(err)
				}
				contentType = form.FormDataContentType()
			} else {
				fmt.Fprintf(&body, `{"model":%q,"prompt":"fixture image"}`, routeSlug)
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+tc.path, &body)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", contentType)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			gotBody, err := io.ReadAll(resp.Body)
			<-h.returned
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("media response status=%d body=%s error=%v", resp.StatusCode, gotBody, err)
			}
			var got, upstream map[string]any
			if err := json.Unmarshal(gotBody, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.response), &upstream); err != nil {
				t.Fatal(err)
			}
			actualUsage, actualPresent := got["usage"]
			expectedUsage, expectedPresent := upstream["usage"]
			if actualPresent != expectedPresent || !reflect.DeepEqual(actualUsage, expectedUsage) {
				t.Fatalf("usage changed from %v to %v, client response %s", expectedUsage, actualUsage, gotBody)
			}
		})
	}
}

func TestStreamedImageUsageIncludesProviderDefaultCount(t *testing.T) {
	t.Parallel()
	got := runMediaCase(t, mediaCase{
		operation: media.OpImageGeneration, mode: "streaming", path: "/v1/images/generations",
		json: `{"model":"{route}","prompt":"a red fox","stream":true}`,
		provider: func(p *routing.Provider) {
			p.OperationDefaults = map[string]connectors.DefaultSet{
				"image_generation": {Dialect: "direct-compatible/image_generation", Values: map[string]json.RawMessage{"n": json.RawMessage("2")}},
			}
		},
		replies: mediaReplyOK("text/event-stream", "data: "+`{"type":"image_generation.completed","b64_json":"`+onePixelPNGBase64+`"}`+"\n\n"),
	})
	usage, ok := got.Usage.(*wire.Usage)
	if got.Status != http.StatusOK || len(got.Upstream) != 1 || !ok || usage.MediaUnits == nil {
		t.Fatalf("HTTP %d, usage = %+v", got.Status, usage)
	}
	var sent struct {
		N int
	}
	if err := json.Unmarshal(got.Upstream[0].JSON, &sent); err != nil || sent.N != 2 || *usage.MediaUnits != strconv.Itoa(sent.N) {
		t.Fatalf("requested %d images, recorded %s (%v)", sent.N, *usage.MediaUnits, err)
	}
}

func TestTranscriptUsageAcrossDeliveryModes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields string
		want         *wire.Usage
	}{
		{"duration", `"usage":{"type":"duration","seconds":1.5}`, &wire.Usage{MediaUnits: new("1.500000")}},
		{"top level duration", `"duration":2,"usage":{"type":"duration","seconds":1.5}`, &wire.Usage{MediaUnits: new("2.000000")}},
		{"duration without usage", `"duration":1.5`, &wire.Usage{MediaUnits: new("1.500000")}},
		{"no counters", `"usage":{}`, nil},
		{"explicit zero", `"usage":{"input_tokens":0,"output_tokens":0}`, &wire.Usage{}},
		{"audio tokens", `"usage":{"type":"tokens","input_tokens":4,"output_tokens":2,"total_tokens":6,"input_tokens_details":{"audio_tokens":3}}`, &wire.Usage{InputTokens: 4, OutputTokens: 2, TotalTokens: 6, AudioInputTokens: new(int64(3))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range []string{"unary", "streaming"} {
				response := `"text":"hello",` + tc.fields + "}"
				replies := mediaReplyOK("application/json", "{"+response)
				var fields [][2]string
				if mode == "streaming" {
					fields = [][2]string{{"stream", "true"}}
					replies = mediaReplyOK("text/event-stream", `data: {"type":"transcript.text.done",`+response+"\n\n")
				}
				got := runMediaCase(t, mediaCase{
					operation: media.OpTranscription, mode: mode, path: "/v1/audio/transcriptions",
					fields: fields, files: []mediaFile{{"file", "silence.wav", "audio/wav", media.SilentWAV(10)}}, replies: replies,
				})
				usage, _ := got.Usage.(*wire.Usage)
				if got.Status != http.StatusOK || !reflect.DeepEqual(usage, tc.want) {
					t.Errorf("%s HTTP %d, usage = %+v, want %+v", mode, got.Status, usage, tc.want)
				}
			}
		})
	}
}
