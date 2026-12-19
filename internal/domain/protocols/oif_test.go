package protocols_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/tests/fidelity"
)

func TestMessagesStreamAppliesSuccessiveDeltas(t *testing.T) {
	frame := func(kind, fields string) string {
		return "event: " + kind + "\ndata: " + `{"type":"` + kind + `"` + fields + "}\n\n"
	}
	start := frame("message_start", `,"message":{"type":"message","role":"assistant","model":"route","content":[],"usage":{"input_tokens":3,"output_tokens":1}}`)
	block := frame("content_block_start", `,"index":3,"content_block":{"type":"text","text":""}`)
	text := frame("content_block_delta", `,"index":3,"delta":{"type":"text_delta","text":"hello"}`)
	closed := start + block + text + frame("content_block_stop", `,"index":3`)
	delta := frame("message_delta", `,"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}`)
	partial := frame("message_delta", `,"delta":{"stop_reason":null},"usage":{"output_tokens":4}`)
	final := frame("message_delta", `,"delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":6}`)
	reasonOnly := frame("message_delta", `,"delta":{"stop_reason":"end_turn"}`)
	usageOnly := frame("message_delta", `,"delta":{},"usage":{"output_tokens":6}`)
	stop := frame("message_stop", "")

	for _, tc := range []struct {
		name, forwarded, rejected string
		finishReason              string
		outputTokens              int64
		truncated, provisional    bool
	}{
		{name: "latest counts and reason", forwarded: closed + delta + final + stop, finishReason: "length", outputTokens: 6},
		{name: "reason deferred", forwarded: closed + partial + final + stop, finishReason: "length", outputTokens: 6},
		{name: "usage omitted later", forwarded: closed + partial + reasonOnly + stop, finishReason: "stop", outputTokens: 4},
		{name: "reason omitted later", forwarded: closed + delta + usageOnly + stop, finishReason: "stop", outputTokens: 6},
		{name: "stop without message delta", forwarded: closed + stop, finishReason: "stop", outputTokens: 1, provisional: true},
		{name: "initial output alone is not final usage", forwarded: closed + reasonOnly + stop, finishReason: "stop"},
		{name: "reason never supplied", forwarded: closed + partial + stop, finishReason: "stop", outputTokens: 4},
		{name: "malformed reason", forwarded: closed, rejected: frame("message_delta", `,"delta":{"stop_reason":42}`) + stop, outputTokens: 1},
		{name: "open content block", forwarded: start + block + text + delta + stop, finishReason: "stop", outputTokens: 4},
		{name: "content after message delta", forwarded: closed + partial, rejected: frame("content_block_start", `,"index":4,"content_block":{"type":"text","text":""}`), outputTokens: 4},
		{name: "missing message stop", forwarded: closed + delta + final, finishReason: "length", outputTokens: 6, truncated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			input := strings.Replace(tc.forwarded+tc.rejected, "event: message_stop", "event: message", 1)
			result, err := protocols.Stream(wire.Anthropic, wire.Anthropic, strings.NewReader(input), 8192, "route", func(frame []byte) error {
				_, err := output.Write(frame)
				return err
			})
			if tc.rejected != "" || tc.truncated {
				var protocolErr *wire.ProtocolError
				if !errors.As(err, &protocolErr) || protocolErr.Truncated != tc.truncated {
					t.Fatalf("expected protocol error (truncated=%t), got %v", tc.truncated, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if err := fidelity.CompareEvents([]byte(tc.forwarded), output.Bytes()); err != nil {
				t.Fatal(err)
			}
			if result.FinishReason != tc.finishReason || result.UsageComplete != (err == nil && tc.outputTokens > 0 && !tc.provisional) {
				t.Fatalf("finish reason = %q, complete usage = %t", result.FinishReason, result.UsageComplete)
			}
			if tc.outputTokens == 0 {
				if result.Usage != nil {
					t.Fatalf("initial output count became final usage: %+v", result.Usage)
				}
			} else if result.Usage == nil || result.Usage.InputTokens != 3 ||
				result.Usage.OutputTokens != tc.outputTokens || result.Usage.TotalTokens != 3+tc.outputTokens {
				t.Fatalf("usage = %+v, want 3 input and %d output tokens", result.Usage, tc.outputTokens)
			}
		})
	}
}
