package fault

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func WriteJSON(w http.ResponseWriter, body any) {
	data, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// StreamWriter commits the client response on the first upstream frame and
// applies a per-frame write deadline so slow readers cannot pin upstream
// work forever.
type StreamWriter struct {
	W      http.ResponseWriter
	Family wire.Format
	// Headers adds the streamed request's own headers, once as the stream is
	// committed and once as it finishes. A writer that only reports an error
	// has none.
	Headers *StreamHeaders
	// ContentType overrides the default stream Content-Type when non-empty.
	ContentType string
	// JSONArray frames internal SSE data payloads as a streamed JSON array
	// instead of forwarding raw SSE frames.
	JSONArray         bool
	Committed         bool
	Written           int64
	SSEErrorDeadline  time.Time
	rc                *http.ResponseController
	deadlineUpdated   time.Time
	terminalDelivered bool
	nextSequence      int
	jsonElements      int
	jsonClosed        bool
}

func (sw *StreamWriter) isBedrock() bool {
	return sw.Family == wire.Bedrock || sw.Family == wire.BedrockInvoke
}

// MarkTerminalDelivered records that a terminal failure frame has already been
// written to the client so Finish will not append a synthetic error frame.
func (sw *StreamWriter) MarkTerminalDelivered() {
	sw.terminalDelivered = true
}

type StreamHeaders struct {
	Opening func(http.Header)
	Closing func(http.Header, bool)
	Error   func(http.Header)
}

// ResponseWriteTimeout bounds unary delivery and each streamed frame.
const (
	ResponseWriteTimeout = 30 * time.Second
	deadlineRefreshEvery = time.Second
)

// ErrClientWrite marks a frame the client could not or would not read; the
// executor classifies it as client cancellation rather than provider failure.
var ErrClientWrite = errors.New("client write failed")

func (sw *StreamWriter) controller() *http.ResponseController {
	if sw.rc == nil {
		sw.rc = http.NewResponseController(sw.W)
	}
	return sw.rc
}

func (sw *StreamWriter) refreshDeadline(rc *http.ResponseController) {
	now := time.Now()
	if sw.deadlineUpdated.IsZero() || now.Sub(sw.deadlineUpdated) >= deadlineRefreshEvery {
		_ = rc.SetWriteDeadline(now.Add(ResponseWriteTimeout))
		sw.deadlineUpdated = now
	}
}

func (sw *StreamWriter) Emit(frame []byte) error {
	return sw.EmitBefore(frame, time.Time{})
}

func (sw *StreamWriter) EmitBefore(frame []byte, deadline time.Time) error {
	if sw.JSONArray {
		return sw.emitJSONArrayBefore(frame, deadline)
	}
	rc := sw.controller()
	if !deadline.IsZero() {
		now := time.Now()
		_ = rc.SetWriteDeadline(now.Add(min(deadline.Sub(now), ResponseWriteTimeout)))
		defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	}
	if !sw.Committed {
		sw.commitHeaders("text/event-stream; charset=utf-8")
	}
	if deadline.IsZero() {
		sw.refreshDeadline(rc)
	}
	if n, err := sw.W.Write(frame); err != nil || n != len(frame) {
		sw.Written += int64(n)
		if err == nil {
			err = io.ErrShortWrite
		}
		return fmt.Errorf("%w: %v", ErrClientWrite, err)
	}
	sw.Written += int64(len(frame))
	if err := rc.Flush(); err != nil {
		return fmt.Errorf("%w: %v", ErrClientWrite, err)
	}
	switch sw.Family {
	case wire.Chat, wire.Completions:
		sw.trackOpenAIStreamFrame(frame)
	case wire.Responses:
		sw.trackResponsesFrame(frame)
	case wire.Anthropic:
		sw.trackAnthropicFrame(frame)
	case wire.Gemini, wire.GeminiStream:
		sw.trackGeminiFrame(frame)
	case wire.Bedrock:
		sw.trackBedrockFrame(frame)
	case wire.GeminiInteractions:
		sw.trackGeminiInteractionsFrame(frame)
	}
	return nil
}

func (sw *StreamWriter) commitHeaders(defaultContentType string) {
	h := sw.W.Header()
	contentType := sw.ContentType
	if contentType == "" {
		contentType = defaultContentType
		if sw.isBedrock() {
			contentType = "application/vnd.amazon.eventstream"
		}
	}
	h.Set("Content-Type", contentType)
	h.Set("X-Accel-Buffering", "no")
	if sw.Headers != nil && sw.Headers.Opening != nil {
		sw.Headers.Opening(h)
	}
	sw.W.WriteHeader(http.StatusOK)
	sw.Committed = true
}

func (sw *StreamWriter) emitJSONArrayBefore(frame []byte, deadline time.Time) error {
	var out bytes.Buffer
	elements := 0
	scanSSEFrame(frame, nil, func(data []byte) {
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 {
			return
		}
		if sw.jsonElements+elements == 0 {
			out.WriteByte('[')
		} else {
			out.WriteString(",\n")
		}
		out.Write(trimmed)
		elements++
	})
	if elements == 0 {
		return nil
	}
	rc := sw.controller()
	if !deadline.IsZero() {
		now := time.Now()
		_ = rc.SetWriteDeadline(now.Add(min(deadline.Sub(now), ResponseWriteTimeout)))
		defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	}
	if !sw.Committed {
		sw.commitHeaders("application/json; charset=utf-8")
	}
	if deadline.IsZero() {
		sw.refreshDeadline(rc)
	}
	payload := out.Bytes()
	if n, err := sw.W.Write(payload); err != nil || n != len(payload) {
		sw.Written += int64(n)
		if err == nil {
			err = io.ErrShortWrite
		}
		return fmt.Errorf("%w: %v", ErrClientWrite, err)
	}
	sw.Written += int64(len(payload))
	sw.jsonElements += elements
	if err := rc.Flush(); err != nil {
		return fmt.Errorf("%w: %v", ErrClientWrite, err)
	}
	return nil
}

func (sw *StreamWriter) writeJSONTail(data []byte, deadline time.Time) {
	rc := sw.controller()
	if !deadline.IsZero() {
		now := time.Now()
		_ = rc.SetWriteDeadline(now.Add(min(deadline.Sub(now), ResponseWriteTimeout)))
		defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	} else {
		sw.refreshDeadline(rc)
	}
	n, _ := sw.W.Write(data)
	sw.Written += int64(n)
	_ = rc.Flush()
}

func scanSSEFrame(frame []byte, onEvent func(name []byte), onData func(data []byte)) {
	var dataBuf bytes.Buffer
	var hasData bool
	flushEvent := func() {
		if !hasData {
			return
		}
		if onData != nil {
			onData(dataBuf.Bytes())
		}
		dataBuf.Reset()
		hasData = false
	}

	remaining := frame
	for len(remaining) > 0 {
		var line []byte
		if idx := bytes.IndexByte(remaining, '\n'); idx >= 0 {
			line = remaining[:idx]
			remaining = remaining[idx+1:]
		} else {
			line = remaining
			remaining = nil
		}
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 {
			flushEvent()
			continue
		}
		if name, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			if onEvent != nil {
				onEvent(bytes.TrimSpace(name))
			}
			continue
		}
		if payload, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			payload = bytes.TrimPrefix(payload, []byte(" "))
			if hasData {
				dataBuf.WriteByte('\n')
			}
			dataBuf.Write(payload)
			hasData = true
		}
	}
	flushEvent()
}

func (sw *StreamWriter) trackOpenAIStreamFrame(frame []byte) {
	if sw.terminalDelivered || !bytes.Contains(frame, []byte("[DONE]")) {
		return
	}
	scanSSEFrame(frame, nil, func(data []byte) {
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			sw.terminalDelivered = true
		}
	})
}

func (sw *StreamWriter) trackResponsesFrame(frame []byte) {
	scanSSEFrame(
		frame,
		func(name []byte) {
			if wire.IsTerminalResponseEvent(string(name)) || bytes.Equal(name, []byte("error")) {
				sw.terminalDelivered = true
			}
		},
		func(data []byte) {
			var envelope struct {
				Type           string `json:"type"`
				SequenceNumber *int   `json:"sequence_number"`
			}
			if err := json.Unmarshal(data, &envelope); err == nil {
				if wire.IsTerminalResponseEvent(envelope.Type) || envelope.Type == "error" {
					sw.terminalDelivered = true
				}
				if envelope.SequenceNumber != nil {
					sw.nextSequence = max(sw.nextSequence, *envelope.SequenceNumber+1)
				} else {
					sw.nextSequence++
				}
			} else {
				sw.nextSequence++
			}
		},
	)
}

func (sw *StreamWriter) trackAnthropicFrame(frame []byte) {
	if sw.terminalDelivered || (!bytes.Contains(frame, []byte("message_stop")) && !bytes.Contains(frame, []byte("error")) && !bytes.Contains(frame, []byte(`\u`))) {
		return
	}
	scanSSEFrame(
		frame,
		func(name []byte) {
			if bytes.Equal(name, []byte("message_stop")) || bytes.Equal(name, []byte("error")) {
				sw.terminalDelivered = true
			}
		},
		func(data []byte) {
			if sw.terminalDelivered {
				return
			}
			var envelope struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &envelope); err == nil {
				if envelope.Type == "message_stop" || envelope.Type == "error" {
					sw.terminalDelivered = true
				}
			}
		},
	)
}

func (sw *StreamWriter) trackGeminiFrame(frame []byte) {
	if sw.terminalDelivered || (!bytes.Contains(frame, []byte("finishReason")) && !bytes.Contains(frame, []byte("promptFeedback")) && !bytes.Contains(frame, []byte(`\u`))) {
		return
	}
	scanSSEFrame(frame, nil, func(data []byte) {
		if sw.terminalDelivered {
			return
		}
		var envelope struct {
			Candidates []struct {
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			PromptFeedback json.RawMessage `json:"promptFeedback"`
		}
		if err := json.Unmarshal(data, &envelope); err == nil {
			for _, candidate := range envelope.Candidates {
				if candidate.FinishReason != "" {
					sw.terminalDelivered = true
					return
				}
			}
			if len(envelope.Candidates) == 0 && len(envelope.PromptFeedback) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.PromptFeedback), []byte("null")) {
				sw.terminalDelivered = true
			}
		}
	})
}

func (sw *StreamWriter) trackBedrockFrame(frame []byte) {
	if sw.terminalDelivered || !bytes.Contains(frame, []byte("messageStop")) {
		return
	}
	dec := eventstream.NewDecoder()
	r := bytes.NewReader(frame)
	var buf []byte
	for r.Len() > 0 {
		msg, err := dec.Decode(r, buf)
		if err != nil {
			return
		}
		if h := msg.Headers.Get(":event-type"); h != nil && h.String() == "messageStop" {
			sw.terminalDelivered = true
			return
		}
	}
}

func (sw *StreamWriter) trackGeminiInteractionsFrame(frame []byte) {
	scanSSEFrame(
		frame,
		func(name []byte) {
			if bytes.Equal(name, []byte("interaction.completed")) || bytes.Equal(name, []byte("error")) {
				sw.terminalDelivered = true
			}
		},
		func(data []byte) {
			var envelope struct {
				EventType string `json:"event_type"`
			}
			if err := json.Unmarshal(data, &envelope); err == nil {
				if envelope.EventType == "interaction.completed" || envelope.EventType == "error" {
					sw.terminalDelivered = true
				}
			}
		},
	)
}

// Finish completes the client response and returns the status it carried.
func (sw *StreamWriter) Finish(failure *Error, cancelled bool) int {
	if sw.Headers != nil && sw.Headers.Closing != nil {
		sw.Headers.Closing(sw.W.Header(), sw.Committed)
	}
	if failure == nil {
		if sw.JSONArray && sw.Committed && !sw.jsonClosed {
			sw.writeJSONTail([]byte("]"), time.Time{})
			sw.jsonClosed = true
		}
		return http.StatusOK
	}
	if cancelled {
		return 0 // the client is gone; nothing more can be delivered
	}
	if !sw.Committed {
		if failure.Status > 0 {
			if sw.Headers != nil && sw.Headers.Error != nil {
				sw.Headers.Error(sw.W.Header())
			}
			WriteSurfaceError(sw.W, failure, sw.Family.Surface())
		}
		return failure.Status
	}
	if sw.terminalDelivered {
		if sw.JSONArray && !sw.jsonClosed {
			sw.writeJSONTail([]byte("]"), time.Time{})
			sw.jsonClosed = true
		}
		return http.StatusOK
	}
	// The response is committed: signal the failure in-band the way the
	// official SDKs detect it, then end the stream without a completion
	// marker so the client cannot mistake it for success.
	if sw.isBedrock() {
		rc := sw.controller()
		headers := eventstream.Headers{}
		headers.Set(":message-type", eventstream.StringValue("exception"))
		headers.Set(":content-type", eventstream.StringValue("application/json"))
		headers.Set(":exception-type", eventstream.StringValue(bedrockStreamExceptionType(failure)))
		payload, _ := json.Marshal(map[string]string{"message": failure.Message, "code": failure.Code})
		sw.refreshDeadline(rc)
		_ = eventstream.NewEncoder().Encode(sw.W, eventstream.Message{Headers: headers, Payload: payload})
		_ = rc.Flush()
		return http.StatusOK
	}
	if !sw.SSEErrorDeadline.IsZero() && time.Until(sw.SSEErrorDeadline) <= 0 {
		return http.StatusOK
	}
	if sw.JSONArray {
		if !sw.jsonClosed {
			body := failure.StreamBody(sw.Family)
			var out bytes.Buffer
			if sw.jsonElements == 0 {
				out.WriteByte('[')
			} else {
				out.WriteString(",\n")
			}
			out.Write(body)
			out.WriteByte(']')
			sw.writeJSONTail(out.Bytes(), sw.SSEErrorDeadline)
			sw.jsonClosed = true
		}
		return http.StatusOK
	}
	var body []byte
	if sw.Family == wire.Responses {
		body = failure.ResponsesStreamBody(sw.nextSequence)
	} else {
		body = failure.StreamBody(sw.Family)
	}
	frame := "data: " + string(body) + "\n\n"
	if sw.Family == wire.Responses || sw.Family == wire.GeminiInteractions || sw.Family.Surface() == "anthropic" {
		frame = "event: error\n" + frame
	}
	_ = sw.EmitBefore([]byte(frame), sw.SSEErrorDeadline)
	return http.StatusOK
}

func WriteAdmissionOverload(w http.ResponseWriter, r *http.Request) {
	WriteSurfaceError(w, Overloaded, RequestSurface(r))
}

func WriteNotFound(w http.ResponseWriter, r *http.Request, surface string) {
	WriteSurfaceError(w, NotFoundError("not_found", "Unknown endpoint "+r.Method+" "+r.URL.Path+"."), surface)
}

// bedrockStreamExceptionType maps committed Bedrock stream failures to
// canonical AWS Smithy EventStream camelCase :exception-type values.
func bedrockStreamExceptionType(e *Error) string {
	if e == nil {
		return "modelStreamErrorException"
	}
	switch e.Code {
	case "modelStreamErrorException", "ModelStreamErrorException", "model_stream_error", "model_stream_error_exception":
		return "modelStreamErrorException"
	case "throttlingException", "ThrottlingException":
		return "throttlingException"
	case "validationException", "ValidationException":
		return "validationException"
	case "serviceUnavailableException", "ServiceUnavailableException":
		return "serviceUnavailableException"
	case "internalServerException", "InternalServerException":
		return "internalServerException"
	}
	switch e.Status {
	case http.StatusTooManyRequests:
		return "throttlingException"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "validationException"
	case http.StatusServiceUnavailable:
		return "serviceUnavailableException"
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout:
		return "internalServerException"
	default:
		return "modelStreamErrorException"
	}
}
