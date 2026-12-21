package code

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
)

type codePayload struct {
	replay       *reasoning.Session
	caller       *wire.Request
	stripped     bool
	rawBody      bool
	customTools  []string
	body         []byte
	query        string
	stream       bool
	translated   bool
	includeUsage bool
}

func (a *codeAttempt) translateResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, response *http.Response, model string, family wire.Format, payload codePayload, uncloaker cloak.ResponseUncloaker) {
	stream := payload.stream
	payload.replay.Headers(w.Header())
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		refusal := requestpolicy.Error(r, code.Refuse(response.StatusCode, "code_upstream_rejected"))
		surface := fault.RequestSurface(r)
		w.Header().Set("Content-Length", strconv.Itoa(len(refusal.SurfaceBody(surface))))
		fault.WriteSurfaceError(w, refusal, surface)
		_ = http.NewResponseController(w).Flush()
		a.observeTranslatedRejection(ctx, response)
		a.end.terminal = true
		return
	}
	writer := &fault.StreamWriter{W: w, Family: family}
	source := upstreamFormat(a.endpoint)
	tools := responseCustomTools(family, payload.customTools)
	caller := payload.caller
	if caller == nil {
		caller = &wire.Request{Family: family, IncludeUsage: payload.includeUsage}
	}
	codec := protocols.PrepareResponse(&wire.Request{Family: source}, caller, model, "").WithReplay(payload.replay.Replay())
	emit := func(frame []byte) error {
		if !writer.Committed {
			payload.replay.Headers(w.Header())
		}
		return writer.Emit(frame)
	}
	completion, upstreamErr := a.translatedCompletion(ctx, response, model, stream, source, tools.emitter(emit), uncloaker, codec)
	body, err := tools.replyBody(completion, stream, upstreamErr)
	if !writer.Committed {
		payload.replay.Headers(w.Header())
	}
	if source == wire.Gemini {
		if unsupported, ok := errors.AsType[*antigravityStateError](err); ok {
			a.observe(ctx, geminiObservation(unsupported.completion, true))
		}
		refusal, refused := errors.AsType[*code.Refusal](err)
		usableUnary := !stream && refused && refusal.Code == "code_upstream_unsupported_state"
		a.observe(ctx, geminiObservation(completion, err == nil || usableUnary))
	}
	if err != nil {
		if source != wire.Gemini && !a.end.terminal {
			a.outcome(ctx, code.Outcome{Origin: "upstream", Kind: "incomplete"})
		}
		writer.Finish(translationFailure(err), ctx.Err() != nil)
		return
	}
	if stream {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func translationFailure(err error) *fault.Error {
	if refusal, ok := errors.AsType[*code.Refusal](err); ok {
		return &fault.Error{Status: refusal.Status, Code: refusal.Code, Type: "api_error", Message: refusal.Code}
	}
	return &fault.Error{Status: 502, Code: "code_upstream_invalid", Type: "api_error", Message: "code_upstream_invalid"}
}

func (a *codeAttempt) observeTranslatedRejection(ctx context.Context, response *http.Response) {
	if response == nil || response.Body == nil {
		return
	}
	body, err := readTranslatedRejection(ctx, response.Body, codewire.MaxBody+1)
	if err == nil && len(body) <= codewire.MaxBody {
		a.observeEncodedUnary(ctx, body, response.Header.Get("Content-Encoding"))
	}
}

func (a *codeAttempt) translatedCompletion(ctx context.Context, response *http.Response, model string, stream bool, source wire.Format, emit wire.Emit, uncloaker cloak.ResponseUncloaker, codec protocols.ResponseCodec) (*wire.Completion, error) {
	invalid := code.Refuse(502, "code_upstream_invalid")
	decodedBody, decodeErr := codewire.OpenDecoder(response.Body, response.Header.Get("Content-Encoding"), codewire.MaxBody)
	if decodeErr != nil {
		return nil, invalid
	}
	defer func() { _ = decodedBody.Close() }()
	if isEventStream(response.Header) {
		return a.translatedStream(ctx, source, decodedBody, model, stream, emit, uncloaker, codec)
	}
	if stream && source == wire.Gemini {
		return nil, invalid
	}
	body, err := io.ReadAll(io.LimitReader(decodedBody, codewire.MaxBody+1))
	if err != nil || len(body) > codewire.MaxBody {
		return nil, invalid
	}
	if a.endpoint.Target == adapter.TargetGemini {
		return codec.Project(body)
	}
	if a.endpoint.Target == adapter.TargetAntigravity {
		unwrapped, stateErr := antigravityResult(body)
		completion, err := codec.Project(unwrapped)
		if err != nil {
			return nil, err
		}
		return completion, stateErr
	}
	status, plain, uncloakErr := uncloakTranslationBody(uncloaker, response.StatusCode, body)
	if uncloakErr != nil {
		return nil, invalid
	}
	if status != response.StatusCode {
		a.response(ctx, status, response.Header)
		a.observeUnary(ctx, plain)
		return nil, code.Refuse(status, "code_upstream_rejected")
	}
	if stream {
		return nil, invalid
	}
	a.observeUnary(ctx, plain)
	return codec.Project(plain)
}

func uncloakTranslationBody(uncloaker cloak.ResponseUncloaker, status int, body []byte) (int, []byte, error) {
	if uncloaker == nil {
		return status, body, nil
	}
	return uncloaker.UncloakUnary(status, body)
}

func (a *codeAttempt) translatedStream(ctx context.Context, source wire.Format, body io.Reader, model string, stream bool, emit wire.Emit, uncloaker cloak.ResponseUncloaker, codec protocols.ResponseCodec) (*wire.Completion, error) {
	if a.endpoint.Target == adapter.TargetGemini {
		return translateCodeStream(codec, body, stream, emit, nil)
	}
	if source == wire.Gemini {
		reader := antigravityStream(a.forwarder.log, body, model)
		defer func() { _ = reader.Close() }()
		return translateCodeStream(codec, reader, stream, emit, nil)
	}
	observe := func(event oif.Event) error {
		a.observe(ctx, a.observer.Event(observedEvent(event)))
		return nil
	}
	reader := uncloakTranslationStream(body, uncloaker)
	return translateCodeStream(codec, reader, stream, emit, observe)
}

func observedEvent(event oif.Event) []byte {
	if control := event.Control(); control != "" {
		return []byte(control)
	}
	return event.Source().Bytes()
}

func uncloakTranslationStream(body io.Reader, uncloaker cloak.ResponseUncloaker) io.Reader {
	if uncloaker == nil {
		return body
	}
	return &sseFrameReader{decoder: sse.NewRawDecoder(body, codewire.MaxBody), transform: uncloaker.UncloakSSEFrame}
}

func translateCodeStream(codec protocols.ResponseCodec, reader io.Reader, stream bool, emit wire.Emit, observe func(oif.Event) error) (*wire.Completion, error) {
	if stream {
		return codec.Stream(reader, codewire.MaxBody, emit, observe)
	}
	return codec.Aggregate(reader, codewire.MaxBody, observe)
}

func withoutCarrier(body []byte, family wire.Format) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte("olpr")) && !bytes.Contains(body, []byte(`\u`)) {
		return body, false, nil
	}
	doc, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return nil, false, err
	}
	stripped, changed, err := protocols.StripReplay(doc, family)
	return stripped.Bytes(), changed, err
}
