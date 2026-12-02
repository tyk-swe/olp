// Package sse decodes and encodes bounded server-sent events independently of
// provider codecs.
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Frame struct {
	Event   *string `json:"event"`
	Data    string  `json:"data"`
	ID      *string `json:"id"`
	RetryMS *uint64 `json:"retry_ms"`
	// Control marks a frame without data lines, which does not dispatch an event.
	Control bool `json:"-"`
}

// DecodeError identifies invalid SSE framing without classifying reader or
// emit errors, which belong to the transport and consumer respectively.
type DecodeError struct{ Detail string }

func (e *DecodeError) Error() string { return e.Detail }

// ErrEventTooLarge marks an event whose wire bytes exceed the decoder limit.
var ErrEventTooLarge = &DecodeError{Detail: "SSE event exceeds byte limit"}

// Decode handles CR/LF/CRLF, comments, a leading BOM and UTF-8 fragmented at
// arbitrary byte boundaries. EOF does not dispatch an unterminated event.
func Decode(r io.Reader, maxEventBytes int, emit func(Frame) error) error {
	events := NewDecoder(r, maxEventBytes)
	for {
		frame, err := events.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := emit(frame); err != nil {
			return err
		}
	}
}

// A Decoder reads the events of a stream one at a time, as Decode does.
type Decoder struct {
	// OnComment, when set, receives each bounded comment line including its
	// leading colon. Returning an error stops decoding. Other consumers ignore
	// comments by default, while transports can forward keepalives promptly.
	OnComment func(string) error
	scanner   *bufio.Scanner
	id        *string
	err       error
}

// NewDecoder reads events from r, each within maxEventBytes of the wire.
func NewDecoder(r io.Reader, maxEventBytes int) *Decoder {
	if maxEventBytes < 1 {
		return &Decoder{err: errors.New("SSE event limit must be positive")}
	}
	scanner := newScanner(r, maxEventBytes)
	scanner.Split(lines(maxEventBytes, bytes.IndexAny))
	return &Decoder{scanner: scanner}
}

func newScanner(r io.Reader, maxEventBytes int) *bufio.Scanner {
	const bomAndLookahead = len("\uFEFF") + 1
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, min(maxEventBytes, math.MaxInt-bomAndLookahead)+bomAndLookahead)
	return scanner
}

// Next returns the next event, or io.EOF once the stream ends. An event's ID
// is the last one the stream set, as SSE clients track it.
func (d *Decoder) Next() (Frame, error) {
	for {
		frame, err := d.NextFrame()
		if err != nil {
			return Frame{}, err
		}
		if !frame.Control {
			frame.ID = d.id
			return frame, nil
		}
	}
}

// NextFrame returns the next data or control frame with only the fields that
// frame set. Re-encoding these frames preserves ID-only frames and their byte
// limits without adding an inherited ID to a later data frame.
func (d *Decoder) NextFrame() (Frame, error) {
	if d.err != nil {
		return Frame{}, d.err
	}
	var event *string
	var id *string
	var retry *uint64
	var firstData string
	var joinedData strings.Builder
	var hasData bool
	for d.scanner.Scan() {
		line := d.scanner.Bytes()
		if !utf8.Valid(line) {
			d.err = &DecodeError{Detail: "invalid UTF-8 in SSE stream"}
			return Frame{}, d.err
		}
		if len(line) == 0 {
			if hasData || event != nil || id != nil || retry != nil {
				if joinedData.Len() != 0 {
					firstData = joinedData.String()
				}
				return Frame{Event: event, Data: firstData, ID: id, RetryMS: retry, Control: !hasData}, nil
			}
			event, retry = nil, nil
			continue
		}
		if line[0] == ':' {
			if d.OnComment != nil {
				if err := d.OnComment(string(line)); err != nil {
					d.err = err
					return Frame{}, err
				}
			}
			continue
		}
		name, field, _ := bytes.Cut(line, []byte(":"))
		value := bytes.TrimPrefix(field, []byte(" "))
		switch string(name) {
		case "data":
			if !hasData {
				firstData = string(value)
				hasData = true
				continue
			}
			if joinedData.Len() == 0 {
				joinedData.WriteString(firstData)
			}
			joinedData.WriteByte('\n')
			joinedData.Write(value)
		case "event":
			if len(value) > 0 {
				eventName := string(value)
				event = &eventName
			} else {
				event = nil
			}
		case "id":
			if bytes.IndexByte(value, '\x00') < 0 {
				eventID := string(value)
				id = &eventID
				d.id = id
			}
		case "retry":
			if len(value) > 0 && bytes.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
				if n, err := strconv.ParseUint(string(value), 10, 64); err == nil {
					retry = &n
				}
			}
		}
	}
	d.err = d.scanner.Err()
	if d.err == nil {
		d.err = io.EOF
	}
	return Frame{}, d.err
}

// Encode writes the frame in its shortest wire form, with a data line for
// each line of its data unless it is a control frame. It never takes more
// bytes than the fields it carries did on the wire.
func (f Frame) Encode() []byte {
	var b bytes.Buffer
	field := func(name, value string) {
		b.WriteString(name)
		if value != "" {
			b.WriteByte(':')
			if strings.HasPrefix(value, " ") {
				// Decoding removes one leading space.
				b.WriteByte(' ')
			}
			b.WriteString(value)
		}
		b.WriteByte('\n')
	}
	if f.Event != nil {
		field("event", *f.Event)
	}
	if f.ID != nil {
		field("id", *f.ID)
	}
	if f.RetryMS != nil {
		field("retry", strconv.FormatUint(*f.RetryMS, 10))
	}
	if !f.Control {
		for line := range strings.SplitSeq(f.Data, "\n") {
			field("data", line)
		}
	}
	b.WriteByte('\n')
	return b.Bytes()
}

// The splitter owns wire-byte accounting, including blank lines and CRLF.
func lines(maxEventBytes int, search func([]byte, string) int) bufio.SplitFunc {
	var progress struct{ eventBytes, scanned int }
	first := true
	skipLF := false
	provisionalLF := false
	return func(data []byte, eof bool) (int, []byte, error) {
		advance := 0
		if skipLF {
			if len(data) == 0 && !eof {
				return 0, nil, nil
			}
			if len(data) > 0 && data[0] == '\n' {
				advance++
			} else if provisionalLF {
				progress.eventBytes--
			}
			skipLF, provisionalLF = false, false
		}
		data = data[advance:]
		if first {
			bom := []byte("\uFEFF")
			if !eof && len(data) < len(bom) && bytes.HasPrefix(bom, data) {
				return advance, nil, nil
			}
			if bytes.HasPrefix(data, bom) {
				advance += len(bom)
				data = data[len(bom):]
			}
			first = false
		}
		if offset := search(data[progress.scanned:], "\r\n"); offset >= 0 {
			i := progress.scanned + offset
			n := i + 1
			trailingCR := data[i] == '\r' && n == len(data) && !eof
			if data[i] == '\r' && n < len(data) && data[n] == '\n' {
				n++
			}
			if n > maxEventBytes-progress.eventBytes {
				return 0, nil, ErrEventTooLarge
			}
			if trailingCR {
				// Dispatch now if a possible LF also fits. Only the exact
				// limit needs another byte or EOF to distinguish CR from CRLF.
				if n == maxEventBytes-progress.eventBytes {
					progress.scanned = i
					return advance, nil, nil
				}
				progress.eventBytes++
				skipLF = true
				provisionalLF = i != 0
			}
			progress.eventBytes += n
			if i == 0 {
				progress.eventBytes = 0
			}
			progress.scanned = 0
			return advance + n, data[:i], nil
		}
		if len(data) > maxEventBytes-progress.eventBytes {
			return 0, nil, ErrEventTooLarge
		}
		if eof && len(data) > 0 {
			progress.scanned = 0
			return advance + len(data), data, nil
		}
		progress.scanned = len(data)
		return advance, nil, nil
	}
}
