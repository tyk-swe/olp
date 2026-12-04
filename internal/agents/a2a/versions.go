package a2a

import (
	"encoding/json"
	"net/http"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
)

const currentProtocol = "a2a-1.0.0"

func supportedProtocol(version string) bool {
	return version == currentProtocol
}

func requestProtocol(r *http.Request) string {
	header := r.Header.Get("A2A-Version")
	query := r.URL.Query().Get("A2A-Version")
	if header != "" && query != "" && protocolVersion(header) != protocolVersion(query) {
		return ""
	}
	if header != "" {
		return protocolVersion(header)
	}
	if query != "" {
		return protocolVersion(query)
	}
	return currentProtocol
}

func protocolVersion(version string) string {
	switch version {
	case string(protocol.Version), "1.0.0":
		return currentProtocol
	default:
		return ""
	}
}

func marshalEvent(event protocol.Event) ([]byte, error) {
	return json.Marshal(protocol.StreamResponse{Event: event})
}

func marshalTask(task *protocol.Task) ([]byte, error) {
	return json.Marshal(task)
}
