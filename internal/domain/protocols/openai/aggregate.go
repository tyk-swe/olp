package openai

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

const maxAggregateItems = 4096

// Aggregates reports whether Aggregate reduces the family's streams.
func Aggregates(family wire.Format) bool {
	return family == wire.Responses
}

// Aggregate reads an upstream's event stream to its end for a caller that did
// not ask to stream, and returns the family's non-streaming result as the
// completion's Body. The stream is validated as it is for a streaming caller.
// OIF keeps no accumulator, so the reducer retains at most maxBytes of the
// result and fails with wire.ErrAggregateTooLarge beyond it. As with Stream, the
// completion summarizes what the stream reported, also on failure; a stream
// that fails or ends before its terminal event has no Body.
func Aggregate(family wire.Format, r io.Reader, maxEventBytes, maxBytes int) (*wire.Completion, error) {
	if !Aggregates(family) {
		return nil, errors.New("no reducer aggregates this family's streams")
	}
	return aggregateResponses(r, maxEventBytes, maxBytes)
}

// aggregateResponses reduces a Responses stream to the response its terminal
// event carries. An upstream may leave that response's output empty and
// deliver each item only in response.output_item.done, so an empty output
// becomes the items the stream completed, in output order.
func aggregateResponses(r io.Reader, maxEventBytes, maxBytes int) (*wire.Completion, error) {
	var terminal json.RawMessage
	var status string
	items := map[int64]json.RawMessage{}
	retained := 0
	c, err := StreamMetadataEvents(wire.Responses, wire.Responses, r, maxEventBytes, "", true, func([]byte) error { return nil }, func(event oif.Event) error {
		kind, _ := event.Source().Root().Lookup("type")
		switch text, _ := kind.Text(); text {
		case "response.output_item.done":
			fields := event.Source().Fields()
			index, indexed := int64Field(fields, "output_index")
			if _, err := object(fields["item"]); !indexed || err != nil {
				return &wire.ProtocolError{Detail: "output item event has no output index or item"}
			}
			if _, done := items[index]; done {
				return &wire.ProtocolError{Detail: "output item completed twice"}
			}
			// Bound per-entry map and sorting overhead independently of payload
			// bytes, including streams of tiny objects with sparse indexes.
			if len(items) >= maxAggregateItems || len(fields["item"]) > maxBytes-retained {
				return wire.ErrAggregateTooLarge
			}
			retained += len(fields["item"])
			items[index] = fields["item"]
		case "response.completed", "response.incomplete", "response.cancelled":
			terminal = event.Source().Fields()["response"]
			status = strings.TrimPrefix(text, "response.")
		}
		return nil
	})
	if err != nil {
		return c, err
	}
	response, err := object(terminal)
	if err != nil {
		return c, &wire.ProtocolError{Detail: "response is not an object"}
	}
	c.Body = terminal
	output, _ := arrayField(response, "output")
	fillItems := len(output) == 0 && len(items) > 0
	if fillItems {
		completed := make([]json.RawMessage, 0, len(items))
		for _, index := range slices.Sorted(maps.Keys(items)) {
			completed = append(completed, items[index])
		}
		response["output"], _ = json.Marshal(completed)
	}
	_, hasStatus := response["status"]
	if !hasStatus {
		response["status"], _ = json.Marshal(status)
	}
	if fillItems || !hasStatus {
		if c.Body, err = json.Marshal(response); err != nil {
			return c, err
		}
	}
	if len(c.Body) > maxBytes {
		c.Body = nil
		return c, wire.ErrAggregateTooLarge
	}
	return c, nil
}
