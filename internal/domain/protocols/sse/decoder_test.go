package sse

import (
	"bufio"
	"bytes"
	"io"
	"reflect"
	"strings"
	"testing"
)

type fragments struct {
	reader io.Reader
	size   int
}

func (f fragments) Read(p []byte) (int, error) { return f.reader.Read(p[:min(len(p), f.size)]) }

func fragmented(data []byte, size int) io.Reader {
	if size < 1 {
		panic("fragment size must be positive")
	}
	return fragments{bytes.NewReader(data), size}
}

func TestFragmentedLineSearchWorkIsBounded(t *testing.T) {
	line := "data: " + strings.Repeat("x", 8<<10)
	wire := line + "\r\n\r\n"
	scanner := bufio.NewScanner(fragmented([]byte(wire), 1))
	examined := 0
	scanner.Split(lines(len(wire), func(data []byte, delimiters string) int {
		examined += len(data)
		return bytes.IndexAny(data, delimiters)
	}))
	if !scanner.Scan() || scanner.Text() != line || !scanner.Scan() || len(scanner.Bytes()) != 0 {
		t.Fatalf("failed to read fragmented event: %v", scanner.Err())
	}
	if budget := 2 * len(wire); examined > budget {
		t.Fatalf("line ending search examined %d bytes for %d wire bytes, want at most %d", examined, len(wire), budget)
	}
}

func TestDecoderRetainsFragmentedFrameValues(t *testing.T) {
	const keepalive = ": keepalive"
	firstData := strings.Repeat("héllo ", 1024)
	secondData := strings.Repeat("goodbye", 1024)
	firstWire := keepalive + "\r\nevent: delta\r\nid: first\r\nretry: 0010\r\ndata: " + firstData + "\r\n\r"
	wire := []byte("\ufeff" + firstWire + "data: " + secondData + "\n\n")
	event, id, retry := "delta", "first", uint64(10)
	wantFirst := Frame{Event: &event, ID: &id, RetryMS: &retry, Data: firstData}
	wantSecond := Frame{Data: secondData}
	for _, width := range []int{1, 4096} {
		decoder := NewDecoder(fragmented(wire, width), len(firstWire))
		var comment string
		decoder.OnComment = func(line string) error {
			comment = line
			return nil
		}
		first, err := decoder.NextFrame()
		if err != nil {
			t.Fatalf("width %d: first frame: %v", width, err)
		}
		second, err := decoder.NextFrame()
		if err != nil || !reflect.DeepEqual(second, wantSecond) {
			t.Fatalf("width %d: unexpected second frame, error %v", width, err)
		}
		if !reflect.DeepEqual(first, wantFirst) || comment != keepalive {
			t.Fatalf("width %d: first frame or comment changed after reading the second frame", width)
		}
	}
	oversized := NewDecoder(fragmented(wire, 1), len(firstWire)-1)
	if _, err := oversized.NextFrame(); err != ErrEventTooLarge {
		t.Fatalf("limit one byte below the wire size: got %v, want %v", err, ErrEventTooLarge)
	}
}

func TestDecodersSanitizeInvalidUTF8(t *testing.T) {
	t.Parallel()
	wire := []byte("data: hi\xffbye\n\n")
	frame, err := NewDecoder(bytes.NewReader(wire), 64).Next()
	if err != nil || frame.Data != "hi\uFFFDbye" {
		t.Fatalf("Decoder invalid UTF-8 = %q err=%v", frame.Data, err)
	}
	raw, err := NewRawDecoder(bytes.NewReader(wire), 64).Next()
	if err != nil || string(raw.Data) != "hi\uFFFDbye" || string(raw.Bytes) != "data: hi\uFFFDbye\n\n" {
		t.Fatalf("RawDecoder invalid UTF-8 = %+v err=%v", raw, err)
	}
	replaced, err := raw.ReplaceData(0, 2, []byte("ok"))
	if err != nil || string(replaced) != "data: ok\uFFFDbye\n\n" {
		t.Fatalf("ReplaceData after sanitization = %q err=%v", replaced, err)
	}
}

func FuzzStreamFragmentation(f *testing.F) {
	f.Add([]byte("\ufeff: ping\r\nid: one\r\nretry: 10\r\n\r\nevent: delta\r\ndata: héllo\r\ndata:\r\n\r\n"), 64, 1)
	f.Add([]byte("data: a\xffb\n\ndata: incomplete\n"), 32, 2)
	f.Add([]byte("id: 2\r\rdata\r\r"), 8, 3)
	const event = "data: x\r\n\r\n"
	f.Add([]byte(event+event), len(event), 1)
	f.Add([]byte(event), len(event)-1, 1)
	f.Fuzz(func(t *testing.T, wire []byte, limit, width int) {
		if len(wire) > 8<<10 || limit < 1 || width < 1 {
			return
		}
		whole := NewDecoder(bytes.NewReader(wire), limit)
		split := NewDecoder(fragmented(wire, width), limit)
		raw := NewRawDecoder(fragmented(wire, width), limit)
		for {
			want, wantErr := whole.NextFrame()
			got, err := split.NextFrame()
			if err != wantErr || !reflect.DeepEqual(got, want) {
				t.Fatalf("fragmented frame = (%+v, %v), whole = (%+v, %v)", got, err, want, wantErr)
			}
			if want.Control {
				continue
			}
			data, rawErr := nextRawData(raw)
			if rawErr != wantErr || data != want.Data {
				t.Fatalf("raw data = (%q, %v), decoded = (%q, %v)", data, rawErr, want.Data, wantErr)
			}
			if wantErr != nil {
				return
			}
		}
	})
}

func nextRawData(decoder *RawDecoder) (string, error) {
	for {
		frame, err := decoder.Next()
		if err != nil || frame.HasData {
			return string(frame.Data), err
		}
	}
}

func TestFrameEncodeCarriageReturnRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		frame     Frame
		wantData  string
		wantEvent *string
		wantID    *string
		wantRetry *uint64
	}{
		{
			name:     "standalone CR in data",
			frame:    Frame{Data: "hello\rworld"},
			wantData: "hello\nworld",
		},
		{
			name:     "CR injection attempt with event and data headers",
			frame:    Frame{Data: "ok\revent: injected\rdata: forged"},
			wantData: "ok\nevent: injected\ndata: forged",
		},
		{
			name:     "double CR frame split attempt",
			frame:    Frame{Data: "first\r\rdata: second"},
			wantData: "first\n\ndata: second",
		},
		{
			name:     "mixed CRLF CR LF and leading space",
			frame:    Frame{Data: "a\r\n b\rc\nd"},
			wantData: "a\n b\nc\nd",
		},
		{
			name: "sanitizes CR and LF in event and id headers",
			frame: Frame{
				Event:   new("delta\revent: fake\ndata: bad"),
				ID:      new("id-1\r\nid: 2"),
				RetryMS: new(uint64(250)),
				Data:    "payload\rline2",
			},
			wantEvent: new("deltaevent: fakedata: bad"),
			wantID:    new("id-1id: 2"),
			wantRetry: new(uint64(250)),
			wantData:  "payload\nline2",
		},
		{
			name: "shortest wire form preserves leading space escaping",
			frame: Frame{
				Event: new(" leading"),
				ID:    new(" id"),
				Data:  " data\r second",
			},
			wantEvent: new(" leading"),
			wantID:    new(" id"),
			wantData:  " data\n second",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire := tc.frame.Encode()
			if bytes.IndexByte(wire, '\r') >= 0 {
				t.Fatalf("encoded wire contains raw CR: %q", wire)
			}
			dec := NewDecoder(bytes.NewReader(wire), max(len(wire), 1))
			got, err := dec.NextFrame()
			if err != nil {
				t.Fatalf("NextFrame() error = %v (wire=%q)", err, wire)
			}
			want := Frame{
				Event:   tc.wantEvent,
				ID:      tc.wantID,
				RetryMS: tc.wantRetry,
				Data:    tc.wantData,
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("decoded = %+v, want %+v (wire=%q)", got, want, wire)
			}
			if extra, err := dec.NextFrame(); err != io.EOF {
				t.Fatalf("expected single frame, got extra=(%+v, %v) from wire=%q", extra, err, wire)
			}
		})
	}
}

func TestFrameEncodeSpacedModes(t *testing.T) {
	t.Parallel()
	frame := Frame{
		ID:      new("evt-1\rid: forged"),
		RetryMS: new(uint64(500)),
		Event:   new("speech.delta\ndata: bad"),
		Data:    "hello\r\nworld\rok\nend",
	}

	multi := frame.EncodeSpaced(EncodeOptions{})
	wantMulti := "id: evt-1id: forged\nretry: 500\nevent: speech.deltadata: bad\ndata: hello\ndata: world\ndata: ok\ndata: end\n\n"
	if string(multi) != wantMulti {
		t.Fatalf("EncodeSpaced(multi) = %q, want %q", multi, wantMulti)
	}
	if bytes.IndexByte(multi, '\r') >= 0 {
		t.Fatalf("EncodeSpaced(multi) contains raw CR: %q", multi)
	}
	dec := NewDecoder(bytes.NewReader(multi), len(multi))
	gotMulti, err := dec.NextFrame()
	if err != nil {
		t.Fatalf("decode multi: %v", err)
	}
	if gotMulti.Data != "hello\nworld\nok\nend" || *gotMulti.Event != "speech.deltadata: bad" || *gotMulti.ID != "evt-1id: forged" || *gotMulti.RetryMS != 500 {
		t.Fatalf("unexpected decoded multi frame: %+v", gotMulti)
	}
	if _, err := dec.NextFrame(); err != io.EOF {
		t.Fatalf("multi frame split unexpectedly: %v", err)
	}

	single := frame.EncodeSpaced(EncodeOptions{SingleLine: true})
	wantSingle := "id: evt-1id: forged\nretry: 500\nevent: speech.deltadata: bad\ndata: hello world ok end\n\n"
	if string(single) != wantSingle {
		t.Fatalf("EncodeSpaced(single) = %q, want %q", single, wantSingle)
	}
	if bytes.IndexByte(single, '\r') >= 0 {
		t.Fatalf("EncodeSpaced(single) contains raw CR: %q", single)
	}
	decSingle := NewDecoder(bytes.NewReader(single), len(single))
	gotSingle, err := decSingle.NextFrame()
	if err != nil {
		t.Fatalf("decode single: %v", err)
	}
	if gotSingle.Data != "hello world ok end" || *gotSingle.Event != "speech.deltadata: bad" || *gotSingle.ID != "evt-1id: forged" || *gotSingle.RetryMS != 500 {
		t.Fatalf("unexpected decoded single frame: %+v", gotSingle)
	}
	if _, err := decSingle.NextFrame(); err != io.EOF {
		t.Fatalf("single frame split unexpectedly: %v", err)
	}
}

func FuzzFrameEncodeRoundTrip(f *testing.F) {
	f.Add("delta", true, "id-1", true, uint64(500), true, "hello\rworld")
	f.Add("ev\rdata: x", true, "id\nevent: y", true, uint64(0), false, "ok\revent: injected\rdata: forged")
	f.Add("\r\n", true, "", true, uint64(10), true, "first\r\rdata: second")
	f.Add("", false, "", false, uint64(0), false, " leading\r\n second\r third\n")

	normalizeMulti := func(s string) string {
		var out strings.Builder
		first := true
		forEachLine(s, func(line string) {
			if !first {
				out.WriteByte('\n')
			}
			first = false
			out.WriteString(strings.ToValidUTF8(line, "\uFFFD"))
		})
		return out.String()
	}
	normalizeSingle := func(s string) string {
		var out bytes.Buffer
		writeSingleLine(&out, s)
		return strings.ToValidUTF8(out.String(), "\uFFFD")
	}

	f.Fuzz(func(t *testing.T, event string, hasEvent bool, id string, hasID bool, retry uint64, hasRetry bool, data string) {
		if len(event)+len(id)+len(data) > 4<<10 {
			return
		}
		frame := Frame{Data: data}
		var wantEvent *string
		if hasEvent {
			frame.Event = &event
			if sanitized := strings.ToValidUTF8(sanitizeHeader(event), "\uFFFD"); sanitized != "" {
				wantEvent = &sanitized
			}
		}
		var wantID *string
		if hasID {
			frame.ID = &id
			if sanitized := strings.ToValidUTF8(sanitizeHeader(id), "\uFFFD"); strings.IndexByte(sanitized, '\x00') < 0 {
				wantID = &sanitized
			}
		}
		var wantRetry *uint64
		if hasRetry {
			frame.RetryMS = &retry
			wantRetry = &retry
		}

		check := func(mode string, wire []byte, wantData string) {
			if bytes.IndexByte(wire, '\r') >= 0 {
				t.Fatalf("%s emitted raw CR: %q", mode, wire)
			}
			dec := NewDecoder(bytes.NewReader(wire), max(len(wire), 1))
			got, err := dec.NextFrame()
			if err != nil {
				t.Fatalf("%s NextFrame error = %v (wire=%q)", mode, err, wire)
			}
			want := Frame{Event: wantEvent, ID: wantID, RetryMS: wantRetry, Data: wantData}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s decoded = %+v, want %+v (wire=%q)", mode, got, want, wire)
			}
			if extra, err := dec.NextFrame(); err != io.EOF {
				t.Fatalf("%s split into extra frame (%+v, %v) from wire=%q", mode, extra, err, wire)
			}
		}

		check("Encode", frame.Encode(), normalizeMulti(data))
		check("EncodeSpaced(multi)", frame.EncodeSpaced(EncodeOptions{}), normalizeMulti(data))
		check("EncodeSpaced(single)", frame.EncodeSpaced(EncodeOptions{SingleLine: true}), normalizeSingle(data))
	})
}
