package code

import (
	"bytes"
	"context"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/gateway/fault"
)

func isEventStream(h http.Header) bool {
	return strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream")
}

type nativeResponseObserver interface {
	observe(context.Context, code.Observation)
	observeUnary(context.Context, []byte)
	outcome(context.Context, code.Outcome)
	response(context.Context, int, http.Header)
	transportFailed(context.Context, error)
}

type nativeResponse struct {
	nativeResponseObserver
	body               io.Reader
	result             *attemptResult
	observer           wire.Observer
	protocol           code.Protocol
	model, publicModel string
	requireTerminal    bool
}

func (a *codeAttempt) deliverNativeResponse(ctx context.Context, w http.ResponseWriter, response *http.Response, acceptEncoding string, uncloaker cloak.ResponseUncloaker) {
	delivery := nativeResponse{
		nativeResponseObserver: a, body: response.Body, result: &a.end.attemptResult, observer: a.observer,
		protocol: a.endpoint.Protocol, model: a.model, publicModel: a.publicModel,
		requireTerminal: codeadapter.IsRunner(a.adapter),
	}
	delivery.deliver(ctx, w, response, acceptEncoding, uncloaker)
}

func (a nativeResponse) deliver(ctx context.Context, w http.ResponseWriter, response *http.Response, acceptEncoding string, uncloaker cloak.ResponseUncloaker) {
	streaming := isEventStream(response.Header)
	needsDecode := !callerAcceptsEncoding(acceptEncoding, response.Header.Get("Content-Encoding"))
	needsTransform := a.model != a.publicModel || uncloaker != nil || needsDecode
	if needsTransform && !streaming {
		a.deliverTransformedUnary(ctx, w, response, uncloaker)
		return
	}
	copyResponseHeaders(w, response, needsTransform)
	w.WriteHeader(response.StatusCode)
	if needsTransform {
		if err := a.copyTransformedStream(ctx, w, response, uncloaker); err != nil {
			a.transportFailed(ctx, err)
		}
	} else {
		a.copyRawResponse(ctx, w, response, streaming)
	}
	copyResponseTrailers(w, response)
}

func callerAcceptsEncoding(acceptEncoding, contentEncoding string) bool {
	coding := strings.ToLower(strings.TrimSpace(contentEncoding))
	if coding == "" || coding == "identity" {
		return true
	}
	if strings.TrimSpace(acceptEncoding) == "" {
		return false
	}
	var exactFound, wildFound bool
	var exactQ, wildQ float64
	for part := range strings.SplitSeq(acceptEncoding, ",") {
		name, q, ok := parseAcceptEncodingToken(part)
		if !ok {
			continue
		}
		if name == coding {
			exactFound, exactQ = true, q
		} else if name == "*" {
			wildFound, wildQ = true, q
		}
	}
	if exactFound {
		return exactQ > 0
	}
	if wildFound {
		return wildQ > 0
	}
	return false
}

func parseAcceptEncodingToken(raw string) (string, float64, bool) {
	parts := strings.Split(raw, ";")
	name := strings.ToLower(strings.TrimSpace(parts[0]))
	if name == "" {
		return "", 0, false
	}
	q := 1.0
	for _, param := range parts[1:] {
		key, val, found := strings.Cut(param, "=")
		if !found || !strings.EqualFold(strings.TrimSpace(key), "q") {
			continue
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err != nil || parsed < 0 || parsed > 1 {
			return "", 0, false
		}
		q = parsed
	}
	return name, q, true
}

func copyResponseHeaders(w http.ResponseWriter, response *http.Response, stripEncoding bool) {
	maps.Copy(w.Header(), wire.ForwardHeaders(response.Header, false))
	if stripEncoding {
		w.Header().Del("Content-Encoding")
		w.Header().Del("Content-Length")
	}
	for name := range wire.ForwardTrailers(response.Trailer, response.Header, false) {
		w.Header().Add("Trailer", name)
	}
}

func copyResponseTrailers(w http.ResponseWriter, response *http.Response) {
	for name, values := range wire.ForwardTrailers(response.Trailer, response.Header, false) {
		w.Header()[http.TrailerPrefix+name] = values
	}
}

func (a nativeResponse) writeFlushed(ctx context.Context, rc *http.ResponseController, w http.ResponseWriter, body []byte) bool {
	_ = rc.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	if _, err := w.Write(body); err != nil {
		a.outcome(ctx, code.Outcome{Origin: "client", Kind: "canceled"})
		return false
	}
	if err := rc.Flush(); err != nil {
		a.outcome(ctx, code.Outcome{Origin: "client", Kind: "canceled"})
		return false
	}
	return true
}

func (a nativeResponse) deliverTransformedUnary(ctx context.Context, w http.ResponseWriter, response *http.Response, uncloaker cloak.ResponseUncloaker) {
	reader, err := wire.OpenDecoder(a.body, response.Header.Get("Content-Encoding"), wire.MaxBody)
	if err != nil {
		a.transportFailed(ctx, code.Refuse(502, "code_upstream_invalid"))
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = reader.Close() }()
	body, readErr := io.ReadAll(io.LimitReader(reader, wire.MaxBody+1))
	if readErr != nil || len(body) > wire.MaxBody {
		a.transportFailed(ctx, code.Refuse(502, "code_upstream_invalid"))
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	finalStatus := response.StatusCode
	if uncloaker != nil {
		uncloakedStatus, uncloakedBody, uncloakErr := uncloaker.UncloakUnary(finalStatus, body)
		if uncloakErr == nil {
			if uncloakedStatus != finalStatus {
				a.response(ctx, uncloakedStatus, response.Header)
			}
			finalStatus, body = uncloakedStatus, uncloakedBody
		}
	}
	a.observeUnary(ctx, body)
	if a.model != a.publicModel {
		if rewritten, rewriteErr := wire.RewriteResponseModel(body, a.model, a.publicModel); rewriteErr == nil {
			body = rewritten
		}
	}
	copyResponseHeaders(w, response, true)
	w.WriteHeader(finalStatus)
	if a.writeFlushed(ctx, http.NewResponseController(w), w, body) {
		a.finishCodeStream(ctx)
	}
	copyResponseTrailers(w, response)
}

func (a nativeResponse) copyTransformedStream(ctx context.Context, w http.ResponseWriter, response *http.Response, uncloaker cloak.ResponseUncloaker) error {
	reader, err := wire.OpenDecoder(a.body, response.Header.Get("Content-Encoding"), wire.MaxBody)
	if err != nil {
		return code.Refuse(502, "code_upstream_invalid")
	}
	defer func() { _ = reader.Close() }()
	rc := http.NewResponseController(w)
	decoder := sse.NewRawDecoder(reader, wire.MaxBody)
	for {
		frame, readErr := decoder.Next()
		if readErr == io.EOF {
			a.finishCodeStream(ctx)
			return nil
		}
		if readErr != nil {
			return readErr
		}
		if frame.HasData {
			a.observe(ctx, a.observer.Event(frame.Data))
		}
		out := transformSSEFrame(frame, a.protocol, a.model, a.publicModel, uncloaker)
		if !a.writeFlushed(ctx, rc, w, out) {
			return nil
		}
	}
}

func transformSSEFrame(frame sse.RawFrame, protocol code.Protocol, model, publicModel string, uncloaker cloak.ResponseUncloaker) []byte {
	current := frame
	if uncloaker != nil && current.HasData {
		if uncloaked, err := uncloaker.UncloakSSEFrame(current); err == nil {
			if reparsed, reErr := reparseSingleFrame(uncloaked); reErr == nil {
				current = reparsed
			} else {
				return uncloaked
			}
		}
	}
	if model != publicModel {
		if rewritten, err := wire.RewriteEventFrame(current, protocol, model, publicModel); err == nil {
			return rewritten
		}
	}
	return current.Bytes
}

func reparseSingleFrame(raw []byte) (sse.RawFrame, error) {
	return sse.NewRawDecoder(bytes.NewReader(raw), wire.MaxBody).Next()
}

func (a nativeResponse) copyRawResponse(ctx context.Context, w http.ResponseWriter, response *http.Response, streaming bool) {
	encoded := response.Header.Get("Content-Encoding")
	events := wire.NewEvents(wire.MaxBody, func(data []byte) { a.observe(ctx, a.observer.Event(data)) })
	var observed []byte
	overflow := false
	buffer := make([]byte, 32<<10)
	rc := http.NewResponseController(w)
	for {
		n, err := a.body.Read(buffer)
		if n > 0 {
			part := buffer[:n]
			if streaming && (encoded == "" || encoded == "identity") {
				events.Write(part)
			} else if !overflow {
				if len(observed)+n <= wire.MaxBody {
					observed = append(observed, part...)
				} else {
					overflow = true
					observed = nil
				}
			}
			if !a.writeFlushed(ctx, rc, w, part) {
				return
			}
		}
		if err != nil {
			if err == io.EOF && !overflow && (!streaming || encoded != "" && encoded != "identity") {
				if decoded, decodeErr := wire.Decode(observed, encoded, wire.MaxBody); decodeErr == nil {
					if streaming {
						events.Write(decoded)
					} else {
						a.observeUnary(ctx, decoded)
					}
				}
			}
			if err == io.EOF {
				a.finishCodeStream(ctx)
			} else if !a.result.terminal && ctx.Err() == nil {
				a.outcome(ctx, code.Outcome{Origin: "gateway", Kind: "transport_error"})
			}
			return
		}
	}
}

func (a nativeResponse) finishCodeStream(ctx context.Context) {
	if !a.result.terminal && !a.requireTerminal {
		if observation, ok := a.observer.Finish(); ok {
			a.observe(ctx, observation)
		}
	}
	if !a.result.terminal && ctx.Err() == nil {
		a.outcome(ctx, code.Outcome{Origin: "upstream", Kind: "incomplete"})
	}
}

func codeModelEvent(body []byte, protocol code.Protocol, from, to string) []byte {
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		return body
	}
	rewritten, err := wire.RewriteEventModel(body, protocol, from, to)
	if err != nil {
		return body
	}
	return rewritten
}
