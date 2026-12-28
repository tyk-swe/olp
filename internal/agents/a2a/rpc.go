package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime"
	"net/http"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/agents/tasks"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/release"
)

const maxRPCBytes = 1 << 20

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func reply(w http.ResponseWriter, id json.RawMessage, result json.RawMessage, failure *rpcError) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(rpcResponse{JSONRPC: "2.0", ID: responseID(id), Result: result, Error: failure})
}

func responseID(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}

func validRequestID(id json.RawMessage) bool {
	if len(id) == 0 || bytes.Equal(id, []byte("null")) {
		return false
	}
	var stringID string
	if json.Unmarshal(id, &stringID) == nil {
		return true
	}
	var numberID json.Number
	return json.Unmarshal(id, &numberID) == nil && numberID != ""
}

func fail(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	reply(w, id, nil, &rpcError{Code: code, Message: message})
}

func (s *Server) rpc(w http.ResponseWriter, r *http.Request) {
	authority, revision, snapshot, status := s.resolve(r)
	if status != 0 {
		writeStatusError(w, status)
		return
	}
	mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaErr != nil || mediaType != "application/json" {
		writeJSONError(w, http.StatusUnsupportedMediaType, "unsupported_binding", "Unsupported binding")
		return
	}
	body, bodyErr := io.ReadAll(io.LimitReader(r.Body, maxRPCBytes+1))
	if bodyErr != nil || len(body) > maxRPCBytes {
		fail(w, nil, -32600, "Request payload validation error")
		return
	}
	if !json.Valid(body) {
		fail(w, nil, -32700, "Invalid JSON payload")
		return
	}
	var request rpcRequest
	if json.Unmarshal(body, &request) != nil {
		fail(w, nil, -32600, "Request payload validation error")
		return
	}
	if !validRequestID(request.ID) {
		fail(w, nil, -32600, "Request payload validation error")
		return
	}
	if request.JSONRPC != "2.0" || request.Method == "" {
		fail(w, request.ID, -32600, "Request payload validation error")
		return
	}
	version := requestProtocol(r)
	if version == "" {
		reply(w, request.ID, nil, rpcFailure(agents.ErrVersionNotSupported))
		return
	}
	call := agents.Call{
		Authority:      authority,
		Publication:    revision,
		LookupRevision: snapshot.Snapshot().FindAgentPublicationRevision,
		ReleaseID:      releaseAffinity(snapshot),
		Version:        version,
		Revalidate: func(ctx context.Context, pinned agent.Revision) bool {
			return s.streamAuthorized(r.WithContext(ctx), authority, pinned)
		},
	}
	switch request.Method {
	case "SendMessage", "SendStreamingMessage":
		var params protocol.SendMessageRequest
		if !decodeParams(request.Params, &params) {
			fail(w, request.ID, -32602, "Invalid parameters")
			return
		}
		if request.Method == "SendStreamingMessage" {
			s.stream(w, request.ID, s.executor.SendStream(r.Context(), call, params))
			return
		}
		result, err := s.executor.Send(r.Context(), call, params)
		if err != nil {
			reply(w, request.ID, nil, rpcFailure(err))
			return
		}
		data, marshalErr := marshalEvent(result)
		if marshalErr != nil {
			reply(w, request.ID, nil, rpcFailure(agents.ErrInternal))
			return
		}
		reply(w, request.ID, data, nil)
	case "GetTask":
		var params protocol.GetTaskRequest
		if !decodeParams(request.Params, &params) {
			fail(w, request.ID, -32602, "Invalid parameters")
			return
		}
		result, err := s.executor.Get(r.Context(), call, params)
		replyTask(w, request.ID, result, err)
	case "CancelTask":
		var params protocol.CancelTaskRequest
		if !decodeParams(request.Params, &params) {
			fail(w, request.ID, -32602, "Invalid parameters")
			return
		}
		result, err := s.executor.Cancel(r.Context(), call, params)
		replyTask(w, request.ID, result, err)
	case "SubscribeToTask":
		var params protocol.SubscribeToTaskRequest
		if !decodeParams(request.Params, &params) {
			fail(w, request.ID, -32602, "Invalid parameters")
			return
		}
		s.stream(w, request.ID, s.executor.Subscribe(r.Context(), call, params))
	case "GetExtendedAgentCard":
		reply(w, request.ID, nil, rpcFailure(agents.ErrExtendedCardNotConfigured))
	case "ListTasks":
		reply(w, request.ID, nil, rpcFailure(agents.ErrUnsupportedOperation))
	case "CreateTaskPushNotificationConfig", "GetTaskPushNotificationConfig", "ListTaskPushNotificationConfigs", "DeleteTaskPushNotificationConfig":
		reply(w, request.ID, nil, rpcFailure(agents.ErrPushNotificationNotSupported))
	default:
		fail(w, request.ID, -32601, "Method not found")
	}
}

func decodeParams(raw json.RawMessage, dst any) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	return json.Unmarshal(trimmed, dst) == nil
}

func releaseAffinity(snapshot *release.Release) string {
	if ids.Valid(snapshot.ID) {
		return snapshot.ID
	}
	return snapshot.Snapshot().Generation().ID
}

func replyTask(w http.ResponseWriter, id json.RawMessage, task *protocol.Task, err error) {
	if err != nil {
		reply(w, id, nil, rpcFailure(err))
		return
	}
	data, marshalErr := json.Marshal(task)
	if marshalErr != nil {
		reply(w, id, nil, rpcFailure(agents.ErrInternal))
		return
	}
	reply(w, id, data, nil)
}

func rpcFailure(err error) *rpcError {
	switch {
	case errors.Is(err, agents.ErrInvalidParameters):
		return &rpcError{-32602, agents.ErrInvalidParameters.Error()}
	case errors.Is(err, agents.ErrTaskNotFound):
		return &rpcError{-32001, agents.ErrTaskNotFound.Error()}
	case errors.Is(err, agents.ErrTaskNotCancelable):
		return &rpcError{-32002, agents.ErrTaskNotCancelable.Error()}
	case errors.Is(err, agents.ErrPushNotificationNotSupported):
		return &rpcError{-32003, agents.ErrPushNotificationNotSupported.Error()}
	case errors.Is(err, agents.ErrStreaming):
		return &rpcError{-32004, agents.ErrStreaming.Error()}
	case errors.Is(err, agents.ErrUnsupportedOperation):
		return &rpcError{-32004, agents.ErrUnsupportedOperation.Error()}
	case errors.Is(err, agents.ErrUnsupportedContentType):
		return &rpcError{-32005, agents.ErrUnsupportedContentType.Error()}
	case errors.Is(err, agents.ErrInvalidAgentResponse):
		return &rpcError{-32006, agents.ErrInvalidAgentResponse.Error()}
	case errors.Is(err, agents.ErrInvalidStream):
		return &rpcError{-32006, agents.ErrInvalidStream.Error()}
	case errors.Is(err, agents.ErrExtendedCardNotConfigured):
		return &rpcError{-32007, agents.ErrExtendedCardNotConfigured.Error()}
	case errors.Is(err, agents.ErrExtensionSupportRequired):
		return &rpcError{-32008, agents.ErrExtensionSupportRequired.Error()}
	case errors.Is(err, agents.ErrVersionNotSupported):
		return &rpcError{-32009, agents.ErrVersionNotSupported.Error()}
	case errors.Is(err, agents.ErrUnboundedWork):
		return &rpcError{-32000, agents.ErrUnboundedWork.Error()}
	case errors.Is(err, tasks.ErrTaskLimit):
		return &rpcError{-32000, "Agent task limit reached"}
	case errors.Is(err, tasks.ErrRateLimit):
		return &rpcError{-32000, "Agent send rate exceeded"}
	}
	if failure, ok := errors.AsType[agents.Failure](err); ok {
		return &rpcError{-32603, failure.Error()}
	}
	return &rpcError{-32603, "Internal error"}
}

func marshalEvent(event protocol.Event) ([]byte, error) {
	return json.Marshal(protocol.StreamResponse{Event: event})
}

func (s *Server) stream(w http.ResponseWriter, id json.RawMessage, events iter.Seq2[protocol.Event, error]) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		reply(w, id, nil, rpcFailure(agents.ErrStreaming))
		return
	}
	next, stop := iter.Pull2(events)
	defer stop()
	first, err, ok := next()
	if err != nil {
		reply(w, id, nil, rpcFailure(err))
		return
	}
	if !ok {
		reply(w, id, nil, rpcFailure(agents.ErrInternal))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	if !writeStreamEvent(w, flusher, id, first) {
		return
	}
	for {
		event, eventErr, more := next()
		if !more {
			return
		}
		if eventErr != nil {
			writeStreamFailure(w, flusher, id, rpcFailure(eventErr))
			return
		}
		if !writeStreamEvent(w, flusher, id, event) {
			return
		}
	}
}

func writeStreamEvent(w http.ResponseWriter, flusher http.Flusher, id json.RawMessage, event protocol.Event) bool {
	result, err := marshalEvent(event)
	if err != nil || event == nil {
		writeStreamFailure(w, flusher, id, rpcFailure(agents.ErrInvalidStream))
		return false
	}
	response, err := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: responseID(id), Result: result})
	if err != nil || len(response)+8 > maxRPCBytes {
		writeStreamFailure(w, flusher, id, rpcFailure(agents.ErrStreamSize))
		return false
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", response); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func writeStreamFailure(w http.ResponseWriter, flusher http.Flusher, id json.RawMessage, failure *rpcError) {
	response, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: responseID(id), Error: failure})
	if _, err := fmt.Fprintf(w, "data: %s\n\n", response); err == nil {
		flusher.Flush()
	}
}
