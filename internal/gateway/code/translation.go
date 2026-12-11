package code

import (
	"bytes"
	"context"
	"crypto/cipher"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/cloak"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/fault"
)

type codePayload struct {
	carrierKey       cipher.AEAD
	includeReasoning bool
	stripped         bool
	customTools      []string
	body             []byte
	query            string
	stream           bool
	translated       bool
	includeUsage     bool
}

func (a *codeAttempt) translateResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, response *http.Response, model string, family wire.Format, payload codePayload, uncloaker cloak.ResponseUncloaker) {
	stream := payload.stream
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
	capture := a.reasoningCapture(source, family, payload)
	completion, upstreamErr := a.translatedCompletion(ctx, response, model, stream, source, family, payload.includeUsage, tools.emitter(capture.emitter(writer.Emit)), uncloaker, capture)
	body, err := tools.replyBody(completion, stream, upstreamErr)
	if err == nil && !stream {
		body, err = capture.reply(body)
	}
	if source == wire.Gemini {
		if unsupported, ok := errors.AsType[*antigravityStateError](err); ok {
			a.observe(ctx, antigravityObservation(unsupported.completion, true))
		}
		refusal, refused := errors.AsType[*code.Refusal](err)
		usableUnary := !stream && refused && refusal.Code == "code_upstream_unsupported_state"
		a.observe(ctx, antigravityObservation(completion, err == nil || usableUnary))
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

func (a *codeAttempt) translatedCompletion(ctx context.Context, response *http.Response, model string, stream bool, source, family wire.Format, includeUsage bool, emit wire.Emit, uncloaker cloak.ResponseUncloaker, capture *reasoningCapture) (*wire.Completion, error) {
	invalid := code.Refuse(502, "code_upstream_invalid")
	if strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		return a.translatedStream(ctx, source, family, response.Body, model, stream, includeUsage, emit, uncloaker, capture)
	}
	if stream && source == wire.Gemini {
		return nil, invalid
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, codewire.MaxBody+1))
	if err != nil || len(body) > codewire.MaxBody {
		return nil, invalid
	}
	if source == wire.Gemini {
		unwrapped, stateErr := antigravityResult(body)
		completion, err := protocols.Decode(source, family, unwrapped, model, "")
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
	capture.unary(plain)
	return protocols.Decode(source, family, plain, model, "")
}

func uncloakTranslationBody(uncloaker cloak.ResponseUncloaker, status int, body []byte) (int, []byte, error) {
	if uncloaker == nil {
		return status, body, nil
	}
	return uncloaker.UncloakUnary(status, body)
}

func (a *codeAttempt) translatedStream(ctx context.Context, source, family wire.Format, body io.Reader, model string, stream, includeUsage bool, emit wire.Emit, uncloaker cloak.ResponseUncloaker, capture *reasoningCapture) (*wire.Completion, error) {
	if source == wire.Gemini {
		reader := antigravityStream(a.forwarder.log, body, model)
		defer func() { _ = reader.Close() }()
		return translateCodeStream(source, family, reader, model, stream, includeUsage, emit, nil, 1)
	}
	observe := func(event oif.Event) error {
		a.observe(ctx, a.observer.Event(observedEvent(event)))
		capture.event(event.Source())
		return nil
	}
	reader := uncloakTranslationStream(body, uncloaker)
	return translateCodeStream(source, family, reader, model, stream, includeUsage, emit, observe, 0)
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
	return &uncloakedStream{source: sse.NewRawDecoder(body, codewire.MaxBody), uncloaker: uncloaker}
}

func translateCodeStream(source, family wire.Format, reader io.Reader, model string, stream, includeUsage bool, emit wire.Emit, observe func(oif.Event) error, expected int64) (*wire.Completion, error) {
	if stream {
		return protocols.StreamWithEvents(source, family, reader, codewire.MaxBody, model, includeUsage, emit, observe, expected)
	}
	if source == wire.Responses {
		return protocols.AggregateTranslatedResponses(family, reader, codewire.MaxBody, model, observe)
	}
	return aggregateCodeStream(source, family, reader, model, observe, expected)
}

type uncloakedStream struct {
	source    *sse.RawDecoder
	uncloaker cloak.ResponseUncloaker
	frame     bytes.Reader
}

func (r *uncloakedStream) Read(p []byte) (int, error) {
	if r.frame.Len() == 0 {
		frame, err := r.source.Next()
		if err != nil {
			return 0, err
		}
		plain, uncloakErr := r.uncloaker.UncloakSSEFrame(frame)
		if uncloakErr != nil {
			return 0, uncloakErr
		}
		r.frame.Reset(plain)
	}
	return r.frame.Read(p)
}

func aggregateCodeStream(source, family wire.Format, reader io.Reader, model string, observe func(oif.Event) error, expected int64) (*wire.Completion, error) {
	var terminal bytes.Reader
	completion, err := protocols.StreamWithEvents(source, wire.Responses, reader, codewire.MaxBody, model, true, func(frame []byte) error {
		terminal.Reset(frame)
		return nil
	}, observe, expected)
	if err != nil {
		return completion, err
	}
	return protocols.AggregateTranslatedResponses(family, &terminal, codewire.MaxBody, model, nil)
}
