package realtime_test

import (
	"testing"

	"github.com/coder/websocket"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/surface/realtime"
)

const create = `{"type":"response.create"}`

func done(id, usage string) string {
	return `{"type":"response.done","response":{"id":"` + id + `","usage":` + usage + `}}`
}

func created(id string) string {
	return `{"type":"response.created","response":{"id":"` + id + `"}}`
}

func provider(tracker *realtime.Tracker, strict bool, frames ...string) *wire.Usage {
	var last *wire.Usage
	for _, frame := range frames {
		last = tracker.ProviderFrame(websocket.MessageText, []byte(frame), strict)
	}
	return last
}

func client(tracker *realtime.Tracker, frames ...string) {
	for _, frame := range frames {
		tracker.ClientFrame(websocket.MessageText, []byte(frame))
	}
}

func TestConcurrentResponsesFinishIndependently(t *testing.T) {
	usage := `{"input_tokens":1,"output_tokens":1}`
	var tracker realtime.Tracker
	client(&tracker, create, create)
	provider(&tracker, true, created("resp_a"), created("resp_b"), done("resp_a", usage))
	if !tracker.Pending() {
		t.Fatal("the second response is no longer owed after the first finished")
	}
	provider(&tracker, true, done("resp_b", usage))
	if tracker.Pending() {
		t.Fatal("both responses finished and one is still owed")
	}
}
