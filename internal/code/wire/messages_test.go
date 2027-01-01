package wire_test

import (
	"bytes"
	"testing"

	"github.com/tyk-swe/olp/internal/code/wire"
)

func TestMessagesUsageEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, usage, want string }{
		{"cache categories are added to input", `{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3,"cache_creation_input_tokens":6}`, `{"Total":24,"Input":19,"Output":5,"Cached":3,"Reasoning":null}`},
		{"without cache categories", `{"input_tokens":10,"output_tokens":5}`, `{"Total":15,"Input":10,"Output":5,"Cached":null,"Reasoning":null}`},
		{"output not reported", `{"input_tokens":10}`, noUsage},
		{"input not reported", `{"output_tokens":5}`, noUsage},
		{"negative count", `{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":-1}`, noUsage},
		{"inexact sum", `{"input_tokens":9007199254740991,"output_tokens":1}`, noUsage},
		// Cache counts are nullable, https://platform.claude.com/docs/en/api/messages/create, accessed 2026-11-28.
		{"null cache categories", `{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":null,"cache_creation_input_tokens":null}`, `{"Total":15,"Input":10,"Output":5,"Cached":null,"Reasoning":null}`},
		{"null output", `{"input_tokens":10,"output_tokens":null}`, noUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := wire.NewMessages().Unary([]byte(`{"id":"msg","type":"message","stop_reason":"end_turn","usage":` + tc.usage + `}`))
			assertUsage(t, got.Usage, tc.want)
		})
	}
}

func TestMessagesStreamUsageWithLeadingBOM(t *testing.T) {
	t.Parallel()
	messages := wire.NewMessages()
	events := wire.NewEvents(1024, func(data []byte) { messages.Event(data) })
	events.Write([]byte("\xef"))
	events.Write([]byte("\xbb\xbfdata: " + `{"type":"message_start","message":{"usage":{"input_tokens":10}}}` + "\n\n"))
	events.Write([]byte("data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}` + "\n\n"))
	got, ok := messages.Finish()
	if !ok {
		t.Fatal("stream did not finish")
	}
	assertUsage(t, got.Usage, `{"Total":19,"Input":10,"Output":9,"Cached":null,"Reasoning":null}`)
}

func TestRejectionBodyPrefix(t *testing.T) {
	t.Parallel()
	if got := wire.RejectionBody(nil); got != nil {
		t.Fatalf("RejectionBody(nil) = %v, want nil", got)
	}
	if got := wire.RejectionBody([]byte{}); got != nil {
		t.Fatalf("RejectionBody(empty) = %v, want nil", got)
	}

	small := []byte(`{"error":"rate_limit_exceeded"}`)
	gotSmall := wire.RejectionBody(small)
	if !bytes.Equal(gotSmall, small) {
		t.Fatalf("RejectionBody(small) = %q, want %q", gotSmall, small)
	}
	small[0] = 'X'
	if gotSmall[0] == 'X' {
		t.Fatal("RejectionBody(small) aliased input slice")
	}

	const limit = 64 << 10
	large := bytes.Repeat([]byte("a"), limit+1024)
	copy(large[:12], "PREFIX-START")
	copy(large[limit-10:limit], "PREFIX-END")
	gotLarge := wire.RejectionBody(large)
	if len(gotLarge) != limit {
		t.Fatalf("len(RejectionBody(large)) = %d, want %d", len(gotLarge), limit)
	}
	if !bytes.Equal(gotLarge, large[:limit]) {
		t.Fatal("RejectionBody(large) did not preserve exact 64 KiB prefix")
	}
	large[0] = 'Z'
	if gotLarge[0] == 'Z' {
		t.Fatal("RejectionBody(large) aliased input slice")
	}
}
