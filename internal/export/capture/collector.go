package capture

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	protocapture "github.com/tyk-swe/olp/internal/domain/protocols/capture"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type Mode string

const (
	Unary     Mode = "unary"
	Streaming Mode = "streaming"
)

func ModeOf(streaming bool) Mode {
	if streaming {
		return Streaming
	}
	return Unary
}

type Identity struct {
	Route         string
	ProjectID     string
	KeyID         string
	EndUserDigest string
	TraceID       string
	SpanID        string
	Outcome       string
	Mode          Mode
}

type state uint8

const (
	collecting state = iota
	spoiled
	finished
	released
)

var (
	errClosed   = errors.New("capture already finished")
	errSpoiled  = errors.New("capture content unusable")
	errEmpty    = errors.New("capture has no content")
	errTooLarge = errors.New("capture record exceeds the policy size")
)

type LocalPayload struct {
	Input     map[string]json.RawMessage
	Output    *string
	ToolCalls []json.RawMessage
	ByteSize  int
}

type Collector struct {
	manager        *Manager
	policyID       string
	etag           string
	requestID      string
	maxBytes       int
	include        []Include
	redactor       *guardrails.Engine
	expiresAt      *time.Time
	localRetention bool

	mu        sync.Mutex
	state     state
	input     map[string]json.RawMessage
	output    strings.Builder
	tools     []json.RawMessage
	toolBytes int
	stream    *protocapture.Stream
}

func (c *Collector) includes(field Include) bool {
	return slices.Contains(c.include, field)
}

func (c *Collector) capturesResponse() bool {
	return c.includes(Output) || c.includes(ToolCalls)
}

func (c *Collector) CaptureDocument(document map[string]json.RawMessage) {
	if !c.includes(Input) {
		return
	}
	if slices.ContainsFunc(inputFields, func(field string) bool { return len(document[field]) > fieldMax }) {
		c.spoil()
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == collecting && beforeExpiry(c.expiresAt, time.Now()) {
		input, ok := inputOf(document)
		if !ok {
			c.state = spoiled
			return
		}
		c.input = input
	}
}

func (c *Collector) CaptureResponse(family wire.Format, body []byte) {
	if !c.capturesResponse() || !beforeExpiry(c.expiresAt, time.Now()) {
		return
	}
	output, calls, err := protocapture.Response(family, body, c.includes(Output), c.includes(ToolCalls))
	if err != nil {
		c.spoil()
		return
	}
	c.captureOutput(output)
	for _, call := range calls {
		c.captureToolCall(call)
	}
}

func (c *Collector) CaptureStreamFrame(family wire.Format, frame []byte) {
	if !c.capturesResponse() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != collecting || !beforeExpiry(c.expiresAt, time.Now()) {
		return
	}
	if c.stream == nil {
		c.stream = protocapture.NewStream(family, fieldMax, c.includes(Output), c.includes(ToolCalls))
	}
	if c.stream.Push(frame) != nil {
		c.state, c.stream = spoiled, nil
	}
}

func (c *Collector) captureOutput(text string) {
	if !c.includes(Output) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != collecting {
		return
	}
	if c.output.Len()+len(text) > fieldMax {
		c.state = spoiled
		return
	}
	c.output.WriteString(text)
}

func (c *Collector) captureToolCall(raw json.RawMessage) {
	if !c.includes(ToolCalls) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != collecting {
		return
	}
	if c.toolBytes+len(raw) > fieldMax {
		c.state = spoiled
		return
	}
	c.tools = append(c.tools, slices.Clone(raw))
	c.toolBytes += len(raw)
}

func (c *Collector) spoil() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == collecting {
		c.state = spoiled
	}
}

func (c *Collector) Finish(ctx context.Context, identity Identity, at time.Time) bool {
	defer c.release()
	if !beforeExpiry(c.expiresAt, time.Now()) {
		return false
	}
	record, local, err := c.recordWithLocal(ctx, identity, at)
	switch {
	case !beforeExpiry(c.expiresAt, time.Now()), errors.Is(err, errClosed):
		return false
	case errors.Is(err, errEmpty):
		c.manager.drop(dropEmpty)
		return false
	case err != nil:
		if c.redactor != nil {
			c.manager.redactionFailed.Add(1)
		}
		c.manager.drop(recordDropReason(err))
		return false
	}
	return c.manager.enqueue(queued{policyID: c.policyID, etag: c.etag, requestID: c.requestID, projectID: identity.ProjectID, at: at, record: record, local: local}, c.expiresAt)
}

func recordDropReason(err error) dropReason {
	switch {
	case errors.Is(err, errTooLarge):
		return dropTooLarge
	case errors.Is(err, errRedaction):
		return dropRedactionFailed
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return dropStale
	default:
		return dropSpoiled
	}
}

func (c *Collector) record(ctx context.Context, identity Identity, at time.Time) ([]byte, error) {
	record, _, err := c.recordWithLocal(ctx, identity, at)
	return record, err
}

func (c *Collector) recordWithLocal(ctx context.Context, identity Identity, at time.Time) ([]byte, *LocalPayload, error) {
	sealed, err := c.seal(identity)
	if err != nil {
		return nil, nil, err
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	collected, err := c.redacted(ctx, sealed)
	if err != nil {
		return nil, nil, errRedaction
	}
	body := payload{
		RequestID: c.requestID, Route: identity.Route, ProjectID: identity.ProjectID, KeyID: identity.KeyID,
		EndUserDigest: identity.EndUserDigest, Mode: identity.Mode,
		TraceID: traceHex(identity.TraceID), SpanID: traceHex(identity.SpanID),
		Input: included(c.includes(Input), collected.input), Output: included(c.includes(Output), collected.output),
		ToolCalls: included(c.includes(ToolCalls), collected.tools),
	}
	if len(body.Input) == 0 && body.Output == "" && len(body.ToolCalls) == 0 {
		return nil, nil, errEmpty
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	record, err := json.Marshal(envelope{
		Data: data, EventID: ids.New(), OccurredAt: at.UTC().Format(time.RFC3339Nano), Outcome: identity.Outcome,
		ProjectID: identity.ProjectID, Route: identity.Route, SourceID: c.requestID, Stream: "captures", Version: 1,
	})
	if err != nil {
		return nil, nil, err
	}
	if len(record) > c.maxBytes {
		return nil, nil, errTooLarge
	}
	var local *LocalPayload
	// Never persist unredacted payloads locally: require an active redactor engine.
	if c.localRetention && c.redactor != nil {
		lp := &LocalPayload{
			Input:     body.Input,
			ToolCalls: body.ToolCalls,
			ByteSize:  len(data),
		}
		if body.Output != "" {
			out := body.Output
			lp.Output = &out
		}
		local = lp
	}
	return record, local, ctx.Err()
}

func (c *Collector) seal(identity Identity) (content, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.state {
	case finished, released:
		return content{}, errClosed
	case spoiled:
		c.state = finished
		return content{}, errSpoiled
	}
	c.state = finished
	// The serving decoder can reject framing or usage after the last captured
	// content, so a failed stream spoils even input-only capture.
	if identity.Mode == Streaming && identity.Outcome != "success" {
		return content{}, errSpoiled
	}
	output, tools, err := c.response(identity.Mode)
	if err != nil || c.redactor != nil && c.includes(Input) && len(c.input) == 0 {
		return content{}, errSpoiled
	}
	return content{input: c.input, output: output, tools: tools}, nil
}

func (c *Collector) response(mode Mode) (string, []json.RawMessage, error) {
	if mode != Streaming || !c.capturesResponse() {
		return c.output.String(), c.tools, nil
	}
	if c.stream == nil {
		return "", nil, errSpoiled
	}
	return c.stream.Finish()
}

func (c *Collector) redacted(ctx context.Context, collected content) (content, error) {
	if c.redactor == nil {
		return collected, nil
	}
	return redact(ctx, c.redactor, collected)
}

func (c *Collector) release() {
	c.mu.Lock()
	previous := c.state
	c.state = released
	c.input, c.stream, c.tools = nil, nil, nil
	c.output.Reset()
	c.mu.Unlock()
	if previous != released {
		c.manager.collectors.Add(-1)
	}
}

type payload struct {
	EndUserDigest string                     `json:"end_user_digest,omitempty"`
	Input         map[string]json.RawMessage `json:"input,omitempty"`
	KeyID         string                     `json:"key_id,omitempty"`
	Mode          Mode                       `json:"mode,omitempty"`
	Output        string                     `json:"output,omitempty"`
	ProjectID     string                     `json:"project_id,omitempty"`
	RequestID     string                     `json:"request_id"`
	Route         string                     `json:"route,omitempty"`
	SpanID        string                     `json:"span_id,omitempty"`
	ToolCalls     []json.RawMessage          `json:"tool_calls,omitempty"`
	TraceID       string                     `json:"trace_id,omitempty"`
}

type envelope struct {
	Data       json.RawMessage `json:"data"`
	EventID    string          `json:"event_id"`
	OccurredAt string          `json:"occurred_at"`
	Outcome    string          `json:"outcome"`
	ProjectID  string          `json:"project_id"`
	Route      string          `json:"route"`
	SourceID   string          `json:"source_id"`
	Stream     string          `json:"stream"`
	Version    int             `json:"version"`
}

func included[T any](include bool, value T) T {
	if include {
		return value
	}
	var zero T
	return zero
}

func traceHex(id string) string {
	if len(id) != 16 && len(id) != 32 || strings.Trim(id, "0") == "" {
		return ""
	}
	return id
}
