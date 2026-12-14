package refs

import (
	"bytes"
	"context"
	"errors"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
)

var errResponseMapping = &wire.ProtocolError{Detail: "stored response mapping failed"}

func (r *Response) Observe(ctx context.Context, fact *events.AttemptFact, event oif.Event) error {
	if r == nil {
		return nil
	}
	observation, lifecycle, err := r.streamUsage.Observe(event)
	if err != nil {
		return errResponseMapping
	}
	if !lifecycle {
		return nil
	}
	return r.observe(ctx, fact, event.Source(), observation)
}

func (r *Response) observe(ctx context.Context, fact *events.AttemptFact, doc oif.Document, observation openai.ResponseUsageObservation) error {
	response, present := doc.Root().Lookup("response")
	if !present || response.Kind() == oif.Null {
		if r.strict() {
			return errResponseMapping
		}
		return nil
	}
	upstream, valid := responseID(response)
	if !valid || r.upstreamID != "" && r.upstreamID != upstream {
		return errResponseMapping
	}
	if r.localID == "" {
		commitCtx, stop := CommitContext(ctx)
		err := r.bind(commitCtx, upstream, observation.Status, response, fact)
		stop()
		if err != nil {
			return &LocalRefusal{Cause: err}
		}
	}
	commitCtx, stop := CommitContext(ctx)
	defer stop()
	if err := r.service.ObserveStoredResponseUsage(commitCtx, r.localID, observation.Status, observation.Usage, observation.Complete); err != nil {
		r.service.log.Warn("retained response observation persistence failed", "error", err)
		return &LocalRefusal{Cause: err}
	}
	return nil
}

func (r *Response) Frame(ctx context.Context, fact *events.AttemptFact, frame []byte, observe bool) ([]byte, error) {
	if r == nil {
		return frame, nil
	}
	i := bytes.Index(frame, []byte("\ndata: "))
	if i < 0 {
		return frame, nil
	}
	payload := bytes.TrimSpace(frame[i+7:])
	if len(payload) == 0 || payload[0] != '{' {
		return frame, nil
	}
	doc, err := oif.ParseJSON(payload, oif.Limits{AllowDuplicateKeys: true, MaxBytes: int(r.service.maxEventBytes)})
	if err != nil || doc.Root().Kind() != oif.Object {
		return nil, errResponseMapping
	}
	nativeEvent, err := oif.NewEvent(wire.Descriptor(wire.Responses, true), doc, "", 0)
	if err != nil {
		return nil, errResponseMapping
	}
	readUsage := openai.ObserveResponseEventUsage
	if observe {
		readUsage = r.streamUsage.Observe
	}
	observation, lifecycle, err := readUsage(nativeEvent)
	if err != nil {
		return nil, errResponseMapping
	}
	if !lifecycle {
		return frame, nil
	}
	if observe {
		if err := r.observe(ctx, fact, doc, observation); err != nil {
			return nil, err
		}
	}
	response, present := doc.Root().Lookup("response")
	if !present || response.Kind() == oif.Null {
		if r.strict() && openai.ResponseEventRequiresIdentity(doc) {
			return nil, errResponseMapping
		}
		return frame, nil
	}
	upstreamID, valid := responseID(response)
	if !valid {
		return nil, errResponseMapping
	}
	if r.localID == "" || r.upstreamID != upstreamID {
		return nil, &LocalRefusal{Cause: errResponseMapping}
	}
	mapped, err := r.projection().ProjectEvent(doc, response, r.strict(), func(upstream string) string {
		commitCtx, stop := CommitContext(ctx)
		defer stop()
		return r.service.PreviousResponseLocal(commitCtx, r.spec.Identity, r.spec.Previous, upstream)
	})
	if err != nil {
		if !r.strict() {
			return nil, &LocalRefusal{Cause: err}
		}
		if _, local := errors.AsType[*LocalRefusal](err); local {
			return nil, err
		}
		return nil, errResponseMapping
	}
	return spliceSSEFrame(frame, i+7, mapped.Bytes()), nil
}
