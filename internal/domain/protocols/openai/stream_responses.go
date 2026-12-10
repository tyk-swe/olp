package openai

import (
	"errors"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type responsesStream struct {
	collect     bool
	route       string
	quotedRoute string
	emit        wire.Emit
	emitDoc     func(oif.Document, bool) error
	done        bool
	terminalErr error
	c           *wire.Completion
	upstreamID  string
}

func (s *responsesStream) frame(f sse.Frame, source oif.Document) error {
	root := source.Root()
	if root.Kind() != oif.Object {
		return &wire.ProtocolError{Detail: "event is not a JSON object"}
	}
	kind, ok := wire.FieldString(root, "type")
	if !ok || kind == "" || strings.ContainsAny(kind, "\r\n\x00") {
		return &wire.ProtocolError{Detail: "event has an invalid type"}
	}
	if f.Event != nil && *f.Event != kind {
		return &wire.ProtocolError{Detail: "event name disagrees with type"}
	}
	if kind == "error" {
		errVal, _ := root.Lookup("error")
		upstream := errorObjectValue(errVal)
		if upstream == nil {
			upstream = &wire.UpstreamError{Message: "upstream reported an error"}
		}
		s.terminalErr, s.done = upstream, true
	}
	eventName := ""
	if f.Event != nil {
		eventName = *f.Event
	}
	observed, err := observeResponseEventValue(eventName, root, kind)
	if err != nil {
		return err
	}
	payload := source.Raw()
	if observed.lifecycle {
		payload, err = s.applyLifecycle(source, kind, observed)
		if err != nil {
			return err
		}
	}
	if s.emitDoc != nil {
		if err := s.emitDoc(source, false); err != nil {
			return err
		}
	} else {
		if err := s.emit(encodeResponsesSSEFrame(f, kind, payload)); err != nil {
			return err
		}
	}
	if s.done {
		return errStreamComplete
	}
	return nil
}

func (s *responsesStream) applyLifecycle(source oif.Document, kind string, observed responseEventValue) (string, error) {
	response := observed.response
	idVal, present := response.Lookup("id")
	upstreamID, valid := idVal.Chars()
	if s.upstreamID != "" && (!present || !valid || upstreamID != s.upstreamID) {
		return source.Raw(), &wire.ProtocolError{Detail: "response identity changed during the stream"}
	}
	if present && valid && upstreamID != "" {
		s.upstreamID = strings.Clone(upstreamID)
	}
	if wire.IsTerminalResponseEvent(kind) {
		completion, err := responseSummaryValue(response, observed.usage.Usage, s.collect)
		if err != nil {
			return source.Raw(), err
		}
		terminalErr := terminalResponseErrorValue(response)
		if terminalErr != nil && kind != "response.failed" {
			return source.Raw(), terminalErr
		}
		if _, invalid := errors.AsType[*wire.ProtocolError](terminalErr); invalid {
			return source.Raw(), terminalErr
		}
		if kind == "response.failed" && terminalErr == nil {
			terminalErr = &wire.UpstreamError{Message: "upstream reported a failed response"}
		}
		completion.UsageComplete = observed.usage.Complete
		completion.Terminal = true
		completion.Failure, _ = errors.AsType[*wire.UpstreamError](terminalErr)
		if completion.Usage == nil && s.c != nil {
			completion.Usage = s.c.Usage
		}
		s.c = completion
		s.terminalErr = terminalErr
		s.done = true
	} else if observed.usage.Usage != nil {
		if s.c == nil {
			s.c = &wire.Completion{}
		}
		if !s.c.UsageComplete {
			s.c.Usage = observed.usage.Usage
			if id, ok := wire.FieldString(response, "id"); ok {
				s.c.UpstreamID = strings.Clone(id)
			}
			if model, ok := wire.FieldString(response, "model"); ok {
				s.c.ProviderModel = strings.Clone(model)
			}
		}
	}
	raw := source.Raw()
	if modelVal, present := response.Lookup("model"); present {
		start, end := modelVal.Bounds()
		if len(raw)-(end-start)+len(s.quotedRoute) > source.Limits().MaxBytes {
			return raw, &responseProjectionError{cause: &oif.SourceError{Code: "byte_limit"}}
		}
		return raw[:start] + s.quotedRoute + raw[end:], nil
	}
	return raw, nil
}

func (s *responsesStream) finish() (*wire.Completion, error) {
	if s.done && s.terminalErr != nil {
		return s.c, s.terminalErr
	}
	if !s.done || s.c == nil {
		return s.c, &wire.ProtocolError{Detail: "stream ended before the terminal response event", Truncated: true}
	}
	return s.c, s.terminalErr
}

func ResponseEventRequiresIdentity(doc oif.Document) bool {
	kind, found := doc.Root().Lookup("type")
	if !found {
		return false
	}
	name, valid := kind.Text()
	return valid && (name == "response.created" || name == "response.in_progress" || name == "response.queued")
}
