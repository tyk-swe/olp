package wire

import (
	"bytes"
	"io"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

func TestSSEFrameSanitizesLineEndingsAndCompactsJSON(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		event     string
		payload   string
		wantWire  string
		wantEvent string
		wantData  string
	}{
		{
			name:      "compacts multi-line JSON with CRLF",
			event:     "response.delta",
			payload:   "{\r\n  \"type\": \"delta\",\r\n  \"text\": \"hi\"\r\n}",
			wantWire:  "event: response.delta\ndata: {\"type\":\"delta\",\"text\":\"hi\"}\n\n",
			wantEvent: "response.delta",
			wantData:  `{"type":"delta","text":"hi"}`,
		},
		{
			name:      "non-JSON payload with standalone CR and injection attempt",
			event:     "",
			payload:   "ok\revent: injected\rdata: forged",
			wantWire:  "data: ok event: injected data: forged\n\n",
			wantEvent: "",
			wantData:  "ok event: injected data: forged",
		},
		{
			name:      "non-JSON payload with double CR frame split attempt",
			event:     "custom\revent: evil\ndata: fake",
			payload:   "first\r\rdata: second",
			wantWire:  "event: customevent: evildata: fake\ndata: first  data: second\n\n",
			wantEvent: "customevent: evildata: fake",
			wantData:  "first  data: second",
		},
		{
			name:      "single-line payload with CR in event header",
			event:     "delta\r\nforged",
			payload:   `{"ok":true}`,
			wantWire:  "event: deltaforged\ndata: {\"ok\":true}\n\n",
			wantEvent: "deltaforged",
			wantData:  `{"ok":true}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SSEFrame(tc.event, tc.payload)
			if bytes.IndexByte(got, '\r') >= 0 {
				t.Fatalf("SSEFrame emitted raw CR: %q", got)
			}
			if string(got) != tc.wantWire {
				t.Fatalf("SSEFrame = %q, want %q", got, tc.wantWire)
			}
			dec := sse.NewDecoder(bytes.NewReader(got), max(len(got), 1))
			frame, err := dec.NextFrame()
			if err != nil {
				t.Fatalf("NextFrame error = %v", err)
			}
			gotEvent := ""
			if frame.Event != nil {
				gotEvent = *frame.Event
			}
			if gotEvent != tc.wantEvent || frame.Data != tc.wantData {
				t.Fatalf("decoded = (event=%q, data=%q), want (event=%q, data=%q)", gotEvent, frame.Data, tc.wantEvent, tc.wantData)
			}
			if extra, err := dec.NextFrame(); err != io.EOF {
				t.Fatalf("expected single frame, got extra=(%+v, %v)", extra, err)
			}
		})
	}
}
