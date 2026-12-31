package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/usage"
)

func validateInvoke(exchange *kernel.PinnedExchange, model string, body []byte) *fault.Error {
	switch {
	case strings.Contains(model, "anthropic.claude"):
		completion, err := protocols.Decode(wire.Anthropic, wire.Anthropic, body, model, "")
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed Claude response.")
		}
		exchange.ObserveUsage(completion.Usage, completion.Usage != nil)
		return nil
	case strings.Contains(model, "amazon.titan-embed-text-"):
		completion, err := protocols.Decode(wire.BedrockEmbeddings, wire.BedrockEmbeddings, body, model, "")
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed Titan embeddings response.")
		}
		exchange.ObserveUsage(completion.Usage, completion.Usage != nil)
		return nil
	case strings.Contains(model, "amazon.titan-image-generator-"):
		if err := validateTitanImage(body); err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed Titan image response.")
		}
		return nil
	}
	if usage := observeGenericInvokeUsage(body); usage != nil {
		exchange.ObserveUsage(usage, true)
	}
	return nil
}

func observeGenericInvokeUsage(body []byte) *wire.Usage {
	var raw struct {
		Usage *struct {
			InputTokens  *int64 `json:"inputTokens"`
			OutputTokens *int64 `json:"outputTokens"`
			TotalTokens  *int64 `json:"totalTokens"`
			Prompt       *int64 `json:"prompt_tokens"`
			Completion   *int64 `json:"completion_tokens"`
			InputSnake   *int64 `json:"input_tokens"`
			OutputSnake  *int64 `json:"output_tokens"`
		} `json:"usage"`
		PromptTokenCount     *int64 `json:"prompt_token_count"`
		GenerationTokenCount *int64 `json:"generation_token_count"`
		InputTextTokenCount  *int64 `json:"inputTextTokenCount"`
	}
	if json.Unmarshal(body, &raw) != nil {
		return nil
	}
	if raw.Usage != nil {
		in := firstNonNilInt64(raw.Usage.InputTokens, raw.Usage.Prompt, raw.Usage.InputSnake)
		out := firstNonNilInt64(raw.Usage.OutputTokens, raw.Usage.Completion, raw.Usage.OutputSnake)
		if in != nil && out != nil && *in >= 0 && *out >= 0 {
			total := *in + *out
			if raw.Usage.TotalTokens != nil && *raw.Usage.TotalTokens >= 0 {
				total = *raw.Usage.TotalTokens
			}
			return &wire.Usage{InputTokens: *in, OutputTokens: *out, TotalTokens: total}
		}
	}
	if raw.PromptTokenCount != nil && raw.GenerationTokenCount != nil && *raw.PromptTokenCount >= 0 && *raw.GenerationTokenCount >= 0 {
		return &wire.Usage{InputTokens: *raw.PromptTokenCount, OutputTokens: *raw.GenerationTokenCount, TotalTokens: *raw.PromptTokenCount + *raw.GenerationTokenCount}
	}
	if raw.InputTextTokenCount != nil && *raw.InputTextTokenCount >= 0 {
		return &wire.Usage{InputTokens: *raw.InputTextTokenCount, TotalTokens: *raw.InputTextTokenCount}
	}
	return nil
}

func firstNonNilInt64(values ...*int64) *int64 {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func validateTitanImage(body []byte) error {
	var encodedWire struct {
		Images []string `json:"images"`
		Error  *string  `json:"error"`
	}
	if json.Unmarshal(body, &encodedWire) != nil {
		return errors.New("invalid Titan image response")
	}
	if encodedWire.Error != nil && *encodedWire.Error != "" {
		return errors.New("provider image error")
	}
	if len(encodedWire.Images) == 0 {
		return errors.New("missing images")
	}
	if slices.Contains(encodedWire.Images, "") {
		return errors.New("empty image payload")
	}
	return nil
}

func bedrockReadFailure(ctx context.Context) (*fault.Error, string) {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return kernel.ClassFailure(kernel.ClassCancelled), kernel.ClassCancelled
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return kernel.ClassFailure(kernel.ClassTimeout), kernel.ClassTimeout
	}
	return fault.ServerError(http.StatusBadGateway, "upstream_error", "The native stream was malformed or truncated."), kernel.ClassProtocol
}

type bedrockStreamState struct {
	usage                   *wire.Usage
	failure                 *fault.Error
	class                   string
	terminal                bool
	completed               bool
	deliveredChunk          bool
	requireExplicitTerminal bool
	authoritativeUsage      bool
	initialUsage            bool
	finalUsage              bool
}

func (st *bedrockStreamState) observeUsage(observation protocols.BedrockObservation) bool {
	observed := observation.Usage
	if observed.Value == nil {
		return true
	}
	merged, err := observed.Merge(st.usage)
	if err != nil {
		return false
	}
	st.usage = merged
	st.authoritativeUsage = st.authoritativeUsage || observed.Authoritative
	st.initialUsage = st.initialUsage || observation.Kind == "message_start" && observed.InputPresent
	st.finalUsage = st.finalUsage || observation.Kind == "message_delta" && observed.OutputPresent
	return true
}

func (s surface) relayStream(ctx context.Context, w http.ResponseWriter, x *kernel.Run, resp *kernel.PinnedResponse, model string) {
	sw := x.StreamWriter(w)
	sw.ContentType = resp.Header.Get("Content-Type")
	opening := sw.Headers.Opening
	sw.Headers.Opening = func(h http.Header) {
		if opening != nil {
			opening(h)
		}
		resp.Exchange.Delivery(usage.ClientUnobserved)
	}
	encoder := eventstream.NewEncoder()
	limit := int(s.kernel.Entry.Config.MaxEventBytes)
	if limit <= 0 {
		limit = 1 << 20
	}
	st := bedrockStreamState{
		class:                   kernel.ClassProtocol,
		requireExplicitTerminal: strings.Contains(model, "anthropic.claude"),
	}
	for s.relayStreamFrame(ctx, sw, encoder, x, resp, limit, &st) {
	}
	completeUsage := st.terminal && (st.authoritativeUsage || st.initialUsage && st.finalUsage)
	resp.Exchange.ObserveUsage(st.usage, completeUsage)
	resp.Exchange.RecordEvidence()
	cancelled := st.class == kernel.ClassCancelled
	if st.failure != nil {
		x.Accounting.Failure = st.failure
		resp.Exchange.Interrupt(st.class, cancelled)
	}
	status := sw.Finish(st.failure, cancelled)
	s.kernel.Settle.Finish(x, &kernel.Outcome{Committed: sw.Committed, Err: st.failure, Cancelled: cancelled}, status)
}

func (s surface) relayStreamFrame(ctx context.Context, sw *fault.StreamWriter, encoder *eventstream.Encoder, x *kernel.Run, resp *kernel.PinnedResponse, limit int, st *bedrockStreamState) bool {
	message, err := awsframe.ReadEvent(resp.Body, limit)
	if errors.Is(err, io.EOF) {
		if !st.terminal {
			if !st.requireExplicitTerminal && st.deliveredChunk {
				st.terminal = true
				if !st.completed {
					resp.Exchange.Complete(kernel.ClassSuccess)
					resp.Exchange.Delivery(usage.ClientTerminal)
					st.completed = true
				}
				return false
			}
			st.failure = fault.ServerError(http.StatusBadGateway, "upstream_error", "The native stream ended without a terminal event.")
		}
		return false
	}
	if err != nil {
		st.failure, st.class = bedrockReadFailure(ctx)
		if st.class == kernel.ClassProtocol {
			resp.Exchange.InvalidNative()
		}
		return false
	}
	observation, err := protocols.ObserveBedrockEvent(&message, limit)
	if err != nil {
		resp.Exchange.InvalidNative()
		st.failure = fault.ServerError(http.StatusBadGateway, "upstream_error", "The native stream contained an invalid event.")
		return false
	}
	if observation.Kind == "message_start" || observation.Kind == "message_delta" {
		st.requireExplicitTerminal = true
	}
	// Invocation metrics alone do not terminate a Claude chunk stream.
	if st.requireExplicitTerminal && observation.Native.Valid() && observation.Kind != "message_stop" {
		observation.Terminal = false
	}
	if !st.observeUsage(observation) {
		resp.Exchange.InvalidNative()
		st.failure = fault.ServerError(http.StatusBadGateway, "upstream_error", "The native stream contained invalid usage counts.")
		return false
	}
	st.terminal = st.terminal || observation.Terminal
	if observation.Failed {
		resp.Exchange.Complete(kernel.ClassUpstreamServer)
		if err := redactBedrockFailure(x, &message, observation); err != nil {
			st.failure = fault.ServerError(http.StatusBadGateway, "upstream_error", "The native error could not be safely delivered.")
			return false
		}
		st.failure = fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider terminated the native stream with an error.")
		st.class = kernel.ClassUpstreamServer
	}
	// Observe completion and usage before a downstream write can fail.
	if observation.Terminal && !observation.Failed && !st.completed {
		resp.Exchange.Complete(kernel.ClassSuccess)
	}
	var encoded bytes.Buffer
	if err := encoder.Encode(&encoded, message); err != nil {
		resp.Exchange.InvalidNative()
		st.failure = fault.ServerError(http.StatusBadGateway, "upstream_error", "The native stream event could not be encoded.")
		return false
	}
	before := sw.Written
	if err := sw.Emit(encoded.Bytes()); err != nil {
		if sw.Written > before {
			resp.Exchange.Delivery(usage.ClientPartial)
		}
		st.failure = fault.ServerError(http.StatusBadGateway, "client_delivery_failed", "The native stream could not be delivered.")
		st.class = kernel.ClassCancelled
		return false
	}
	if observation.Failed {
		sw.MarkTerminalDelivered()
	} else if observation.Native.Valid() {
		st.deliveredChunk = true
	}
	x.Delivered(s.kernel.Entry.Now())
	if st.terminal {
		resp.Exchange.Delivery(usage.ClientTerminal)
		st.completed = true
	} else {
		resp.Exchange.Delivery(usage.ClientPartial)
	}
	return !observation.Failed
}

func redactBedrockFailure(x *kernel.Run, message *eventstream.Message, observation protocols.BedrockObservation) error {
	sensitive := x.Accounting.Sensitive()
	source := observation.Source
	if source.Valid() {
		var err error
		source, err = fault.RedactNativeFailureDocument(source, sensitive)
		if err != nil {
			return err
		}
	}
	if observation.Native.Valid() {
		redacted, err := fault.RedactNativeFailureDocument(observation.Native, sensitive)
		if err != nil {
			return err
		}
		// Rebuild the base64 field from the decoded chunk whenever either
		// layer changed. The envelope may contain other provider diagnostics.
		if redacted != observation.Native || source != observation.Source {
			encoded, _ := json.Marshal(redacted.Bytes())
			source, err = oif.Apply(source, []oif.Change{{Pointer: "/bytes", Value: string(encoded), Origin: oif.ExplicitTransform, Reason: "provider error credential redaction"}})
			if err != nil {
				return err
			}
		}
	}
	message.Payload = source.Bytes()
	for index, header := range message.Headers {
		if sensitive.Contains(header.Name) {
			return errors.New("native error has a credential-bearing header name")
		}
		switch value := header.Value.(type) {
		case eventstream.StringValue:
			message.Headers[index].Value = eventstream.StringValue(sensitive.Redact(string(value)))
		case eventstream.BytesValue:
			message.Headers[index].Value = eventstream.BytesValue(sensitive.Redact(string(value)))
		}
	}
	return nil
}
