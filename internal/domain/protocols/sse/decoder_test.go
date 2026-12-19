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
