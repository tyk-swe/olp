package sse

import (
	"bufio"
	"bytes"
	"io"
	"math"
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

func TestEventLimitCountsWireBytesAcrossFragmentation(t *testing.T) {
	for _, tc := range []struct {
		name, wire, data string
	}{
		{"lf", "data: x\n\n", "x"},
		{"cr", "data: x\r\r", "x"},
		{"crlf", "data: x\r\n\r\n", "x"},
		{"mixed", "data: x\r\n\r", "x"},
		{"multiline", "data: x\rdata: y\n\r\n", "x\ny"},
		{"multiline with empty lines", "data:\r\ndata: x\ndata:\n\n", "\nx\n"},
		{"comments and ignored fields", ": keepalive\r\nunknown: value\r\ndata: x\r\n\r\n", "x"},
		{"empty data", "data:\r\n\r\n", ""},
		{"utf8", "data: héllo 🌍\r\n\r\n", "héllo 🌍"},
		{"bom", "\ufeffdata: x\r\n\r\n", "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A second event verifies that accounting resets and a delayed LF
			// belongs to the preceding CR, even at the exact event limit.
			withoutBOM := strings.TrimPrefix(tc.wire, "\ufeff")
			wire := tc.wire + withoutBOM
			for width := 1; width <= len(wire); width++ {
				for _, limit := range []int{len(withoutBOM) - 1, len(withoutBOM), len(withoutBOM) + 1} {
					var frames []Frame
					err := Decode(fragmented([]byte(wire), width), limit, func(frame Frame) error {
						frames = append(frames, frame)
						return nil
					})
					if limit < len(withoutBOM) {
						if err == nil || len(frames) != 0 {
							t.Fatalf("width=%d limit=%d: frames=%+v error=%v; want rejection before dispatch", width, limit, frames, err)
						}
					} else if want := []Frame{{Data: tc.data}, {Data: tc.data}}; err != nil || !reflect.DeepEqual(frames, want) {
						t.Fatalf("width=%d limit=%d: frames=%+v error=%v; want %+v", width, limit, frames, err, want)
					}
				}
			}
		})
	}
}

func TestDecodersAcceptSmallEventsWithLargeLimit(t *testing.T) {
	t.Parallel()
	const wire = "data: sample\n\n"
	frame, err := NewDecoder(strings.NewReader(wire), math.MaxInt).Next()
	if err != nil || frame.Data != "sample" {
		t.Fatalf("decoded event data = %q, error = %v", frame.Data, err)
	}
	raw, err := NewRawDecoder(strings.NewReader(wire), math.MaxInt).Next()
	if err != nil || string(raw.Bytes) != wire || string(raw.Data) != "sample" {
		t.Fatalf("raw event = %+v, error = %v", raw, err)
	}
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

func TestRawFramesPreserveLiteralFramingAndDataRanges(t *testing.T) {
	wire := "\xef\xbb\xbf: before\r\nid: one\r\nretry: 0010\r\nx-vendor: yes\r\ndata: {\r\n: middle\r\ndata:\t\"model\" : \"native\"}\r\n\r\n: after\n"
	for _, width := range []int{1, 2, 7, len(wire)} {
		decoder := NewRawDecoder(fragmented([]byte(wire), width), 4096)
		var output strings.Builder
		for {
			frame, err := decoder.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if !frame.HasData {
				output.Write(frame.Bytes)
				continue
			}
			if string(frame.Data) != "{\n\t\"model\" : \"native\"}" {
				t.Fatalf("width %d changed joined data %q", width, frame.Data)
			}
			start := bytes.Index(frame.Data, []byte(`"native"`))
			rewritten, err := frame.ReplaceData(start, start+len(`"native"`), []byte(`"alias"`))
			if err != nil {
				t.Fatal(err)
			}
			output.Write(rewritten)
		}
		if output.String() != strings.Replace(wire, `"native"`, `"alias"`, 1) {
			t.Fatalf("width %d changed raw framing %q", width, output.String())
		}
	}
}

func TestRawFrameReplacementKeepsDataLineBoundaries(t *testing.T) {
	const wire = "id: event\r\ndata: first\r\n: keepalive\r\ndata: last\r\n\r\n"
	for _, test := range []struct {
		name, want string
		start, end int
	}{
		{"whole first line", strings.Replace(wire, "first", "alias", 1), 0, 5},
		{"whole last line", strings.Replace(wire, "last", "alias", 1), 6, 10},
		{"insert at start", strings.Replace(wire, "first", "aliasfirst", 1), 0, 0},
		{"insert at end", strings.Replace(wire, "last", "lastalias", 1), 10, 10},
		{"crosses lines", "", 4, 7},
		{"reversed", "", 4, 2},
		{"before data", "", -1, 2},
		{"after data", "", 7, 11},
	} {
		t.Run(test.name, func(t *testing.T) {
			decoder := NewRawDecoder(strings.NewReader(wire), len(wire))
			control, controlErr := decoder.Next()
			frame, frameErr := decoder.Next()
			if controlErr != nil || frameErr != nil || control.HasData || string(control.Bytes) != "id: event\r\n" || !frame.HasData || string(frame.Data) != "first\nlast" {
				t.Fatalf("invalid raw frames %+v %+v, errors %v %v", control, frame, controlErr, frameErr)
			}
			replaced, err := frame.ReplaceData(test.start, test.end, []byte("alias"))
			if test.want == "" {
				if err == nil {
					t.Fatalf("invalid replacement produced %q, error %v", replaced, err)
				}
				return
			}
			if err != nil || string(control.Bytes)+string(replaced) != test.want {
				t.Fatalf("replacement changed framing %q, error %v", replaced, err)
			}
		})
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
