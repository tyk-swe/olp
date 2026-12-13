package openai

import (
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// LiftEvent is shared by the family stream adapters. Framing remains owned by
// the transport decoder; JSON ambiguity is rejected before dialect projection.
func LiftEvent(family wire.Format, data, name string, sequence uint64, maxBytes int) (oif.Event, error) {
	d := wire.Descriptor(family, true)
	if data == "[DONE]" {
		return oif.ControlEvent(d, name, data, sequence), nil
	}
	source, err := oif.ParseJSONString(data, oif.Limits{MaxBytes: maxBytes, AllowDuplicateKeys: true})
	if err != nil {
		return oif.Event{}, &wire.ProtocolError{Detail: err.Error()}
	}
	return oif.NewEvent(d, source, name, sequence)
}

func LiftSSE(family wire.Format, frame sse.Frame, sequence uint64, maxBytes int) (oif.Event, error) {
	return liftSSE(family, frame, sequence, maxBytes, false)
}

func liftSSE(family wire.Format, frame sse.Frame, sequence uint64, maxBytes int, validUTF8 bool) (oif.Event, error) {
	name := ""
	if frame.Event != nil {
		name = *frame.Event
	}
	d := wire.Descriptor(family, true)
	var event oif.Event
	if frame.Data == "[DONE]" {
		event = oif.ControlEvent(d, name, frame.Data, sequence)
	} else {
		var source oif.Document
		var err error
		if validUTF8 {
			source, err = oif.ParseValidJSONString(frame.Data, oif.Limits{MaxBytes: maxBytes, AllowDuplicateKeys: true})
		} else {
			source, err = oif.ParseJSONString(frame.Data, oif.Limits{MaxBytes: maxBytes, AllowDuplicateKeys: true})
		}
		if err != nil {
			return oif.Event{}, &wire.ProtocolError{Detail: err.Error()}
		}
		event, err = oif.NewEvent(d, source, name, sequence)
		if err != nil {
			return oif.Event{}, err
		}
	}
	framing := oif.Framing{}
	if frame.ID != nil {
		framing.ID = *frame.ID
		framing.HasID = true
	}
	if frame.RetryMS != nil {
		framing.RetryMillis = *frame.RetryMS
		framing.HasRetry = true
	}
	return event.WithFraming(framing), nil
}

func ParseStreamFrame(p *oif.Parser, family wire.Format, frame sse.Frame, sequence uint64, maxBytes int, needEvent bool) (oif.Document, oif.Event, error) {
	if needEvent {
		event, err := liftSSE(family, frame, sequence, maxBytes, true)
		if err != nil {
			return oif.Document{}, oif.Event{}, err
		}
		return event.Source(), event, nil
	}
	if frame.Data == "[DONE]" {
		return oif.Document{}, oif.Event{}, nil
	}
	doc, err := p.ParseValidString(frame.Data, oif.Limits{MaxBytes: maxBytes, AllowDuplicateKeys: true})
	if err != nil {
		return oif.Document{}, oif.Event{}, &wire.ProtocolError{Detail: err.Error()}
	}
	return doc, oif.Event{}, nil
}

func liftResult(family wire.Format, body []byte) (oif.Result, error) {
	doc, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return oif.Result{}, &wire.ProtocolError{Detail: err.Error()}
	}
	return oif.NewResult(wire.Descriptor(family, false), doc, oif.Complete)
}
