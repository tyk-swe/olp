package httpwire

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
)

const maxBufferedRequestHeader = 1 << 20

type RequestHeaderOrder func(method, requestTarget string) []string

func NewOrderedRequestConn(conn net.Conn, order RequestHeaderOrder) net.Conn {
	if conn == nil || order == nil {
		return conn
	}
	return &orderedRequestConn{Conn: conn, order: order}
}

type orderedRequestConn struct {
	net.Conn
	order RequestHeaderOrder

	mu            sync.Mutex
	header        []byte
	bodyRemaining int64
	chunked       *chunkedRequestTracker
}

func (c *orderedRequestConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	originalLength := len(p)
	consumed := 0
	remaining := p
	for len(remaining) > 0 {
		if c.bodyRemaining > 0 {
			written, next, err := c.writeBody(remaining)
			consumed += written
			if err != nil {
				return consumed, err
			}
			remaining = next
			continue
		}
		if c.chunked != nil {
			written, next, err := c.writeChunked(remaining)
			consumed += written
			if err != nil {
				return consumed, err
			}
			remaining = next
			continue
		}
		if len(c.header) == 0 && !isHTTPMethodPrefix(remaining) {
			written, err := writeAll(c.Conn, remaining)
			consumed += written
			if err != nil {
				return consumed, err
			}
			return originalLength, nil
		}
		done, written, next, err := c.writeHeader(remaining)
		if err != nil {
			if done {
				return originalLength, err
			}
			return consumed, err
		}
		if !done {
			return originalLength, nil
		}
		consumed += written
		remaining = next
	}
	return originalLength, nil
}

func (c *orderedRequestConn) writeBody(remaining []byte) (int, []byte, error) {
	count := boundedSliceLen(len(remaining), c.bodyRemaining)
	written, err := writeAll(c.Conn, remaining[:count])
	c.bodyRemaining -= int64(written)
	return written, remaining[count:], err
}

func (c *orderedRequestConn) writeChunked(remaining []byte) (int, []byte, error) {
	preview := c.chunked.clone()
	chunkBytes, _, err := preview.consume(remaining)
	if err != nil {
		return 0, nil, err
	}
	written, errWrite := writeAll(c.Conn, remaining[:chunkBytes])
	_, completed, errConsume := c.chunked.consume(remaining[:written])
	if errConsume != nil {
		return written, nil, errConsume
	}
	if completed {
		c.chunked = nil
	}
	return written, remaining[chunkBytes:], errWrite
}

func (c *orderedRequestConn) writeHeader(remaining []byte) (bool, int, []byte, error) {
	previousLength := len(c.header)
	c.header = append(c.header, remaining...)
	headerEnd := bytes.Index(c.header, []byte("\r\n\r\n"))
	if headerEnd < 0 {
		if len(c.header) > maxBufferedRequestHeader {
			return false, 0, nil, fmt.Errorf("httpwire: request header exceeds %d bytes", maxBufferedRequestHeader)
		}
		return false, 0, nil, nil
	}

	headerEnd += len("\r\n\r\n")
	rawHeader := c.header[:headerEnd]
	trailingBody := c.header[headerEnd:]
	c.header = nil
	currentHeaderBytes := min(len(remaining), max(0, headerEnd-previousLength))

	ordered, contentLength, chunked := orderRequestHeader(rawHeader, c.order)
	if _, err := writeAll(c.Conn, ordered); err != nil {
		return true, 0, nil, err
	}
	if chunked {
		c.chunked = newChunkedRequestTracker()
	} else {
		c.bodyRemaining = contentLength
	}
	return true, currentHeaderBytes, trailingBody, nil
}

func orderRequestHeader(header []byte, order RequestHeaderOrder) ([]byte, int64, bool) {
	lines := bytes.Split(header[:len(header)-len("\r\n\r\n")], []byte("\r\n"))
	if len(lines) == 0 {
		return header, 0, false
	}
	requestParts := strings.SplitN(string(lines[0]), " ", 3)
	if len(requestParts) != 3 {
		return header, requestContentLength(lines[1:]), requestUsesChunkedEncoding(lines[1:])
	}

	desired := order(requestParts[0], requestParts[1])
	if len(desired) == 0 {
		return header, requestContentLength(lines[1:]), requestUsesChunkedEncoding(lines[1:])
	}

	headerLines := lines[1:]
	orderedLines := reorderHeaderLines(lines[0], headerLines, desired)
	var output bytes.Buffer
	for _, line := range orderedLines {
		output.Write(line)
		output.WriteString("\r\n")
	}
	output.WriteString("\r\n")
	return output.Bytes(), requestContentLength(headerLines), requestUsesChunkedEncoding(headerLines)
}

func reorderHeaderLines(requestLine []byte, headerLines [][]byte, desired []string) [][]byte {
	used := make([]bool, len(headerLines))
	orderedLines := [][]byte{requestLine}
	for _, name := range desired {
		for index, line := range headerLines {
			if used[index] || !headerLineNamed(line, name) {
				continue
			}
			orderedLines = append(orderedLines, rewriteHeaderName(line, name))
			used[index] = true
		}
	}
	for index, line := range headerLines {
		if !used[index] {
			orderedLines = append(orderedLines, line)
		}
	}
	return orderedLines
}

func rewriteHeaderName(line []byte, name string) []byte {
	colon := bytes.IndexByte(line, ':')
	if colon <= 0 || name == "" {
		return line
	}
	return append(append([]byte(nil), name...), line[colon:]...)
}

func headerLineNamed(line []byte, name string) bool {
	colon := bytes.IndexByte(line, ':')
	return colon > 0 && strings.EqualFold(string(line[:colon]), name)
}

func isHTTPTokenChar(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '!' || b == '#' || b == '$' || b == '%' || b == '&' ||
		b == '\'' || b == '*' || b == '+' || b == '-' || b == '.' ||
		b == '^' || b == '_' || b == '`' || b == '|' || b == '~'
}

func isHTTPMethodPrefix(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	for i, b := range p {
		if b == ' ' && i > 0 {
			return true
		}
		if !isHTTPTokenChar(b) {
			return false
		}
	}
	return true
}

func requestContentLength(lines [][]byte) int64 {
	for _, line := range lines {
		if !headerLineNamed(line, "Content-Length") {
			continue
		}
		colon := bytes.IndexByte(line, ':')
		value := strings.TrimSpace(string(line[colon+1:]))
		length, err := strconv.ParseInt(value, 10, 64)
		if err == nil && length > 0 {
			return length
		}
		return 0
	}
	return 0
}

func requestUsesChunkedEncoding(lines [][]byte) bool {
	for _, line := range lines {
		if !headerLineNamed(line, "Transfer-Encoding") {
			continue
		}
		colon := bytes.IndexByte(line, ':')
		for encoding := range strings.SplitSeq(string(line[colon+1:]), ",") {
			if strings.EqualFold(strings.TrimSpace(encoding), "chunked") {
				return true
			}
		}
	}
	return false
}

type chunkedRequestTracker struct {
	state         uint8
	line          []byte
	dataRemaining int64
	crlfPosition  int
	trailers      []byte
}

const (
	chunkedReadingSize uint8 = iota
	chunkedReadingData
	chunkedReadingDataCRLF
	chunkedReadingTrailers
)

func newChunkedRequestTracker() *chunkedRequestTracker {
	return &chunkedRequestTracker{state: chunkedReadingSize}
}

func (t *chunkedRequestTracker) clone() *chunkedRequestTracker {
	cloned := *t
	cloned.line = append([]byte(nil), t.line...)
	cloned.trailers = append([]byte(nil), t.trailers...)
	return &cloned
}

func (t *chunkedRequestTracker) consume(data []byte) (int, bool, error) {
	consumed := 0
	for consumed < len(data) {
		switch t.state {
		case chunkedReadingSize:
			next, err := t.consumeSize(data[consumed])
			consumed++
			if err != nil {
				return consumed, false, err
			}
			_ = next
		case chunkedReadingData:
			chunkBytes := boundedSliceLen(len(data)-consumed, t.dataRemaining)
			consumed += chunkBytes
			t.dataRemaining -= int64(chunkBytes)
			if t.dataRemaining == 0 {
				t.crlfPosition = 0
				t.state = chunkedReadingDataCRLF
			}
		case chunkedReadingDataCRLF:
			if err := t.consumeDataCRLF(data[consumed]); err != nil {
				return consumed, false, err
			}
			consumed++
		case chunkedReadingTrailers:
			done, err := t.consumeTrailer(data[consumed])
			consumed++
			if err != nil {
				return consumed, false, err
			}
			if done {
				return consumed, true, nil
			}
		default:
			return consumed, false, fmt.Errorf("httpwire: invalid chunk parser state %d", t.state)
		}
	}
	return consumed, false, nil
}

func (t *chunkedRequestTracker) consumeSize(b byte) (bool, error) {
	t.line = append(t.line, b)
	if len(t.line) > maxBufferedRequestHeader {
		return false, fmt.Errorf("httpwire: chunk size line exceeds %d bytes", maxBufferedRequestHeader)
	}
	if len(t.line) < 2 || !bytes.Equal(t.line[len(t.line)-2:], []byte("\r\n")) {
		return false, nil
	}
	sizeText := strings.TrimSpace(string(t.line[:len(t.line)-2]))
	if extension := strings.IndexByte(sizeText, ';'); extension >= 0 {
		sizeText = strings.TrimSpace(sizeText[:extension])
	}
	size, err := strconv.ParseInt(sizeText, 16, 64)
	if err != nil || size < 0 {
		return false, fmt.Errorf("httpwire: invalid chunk size %q", sizeText)
	}
	t.line = t.line[:0]
	if size == 0 {
		t.state = chunkedReadingTrailers
		return true, nil
	}
	t.dataRemaining = size
	t.state = chunkedReadingData
	return true, nil
}

func (t *chunkedRequestTracker) consumeDataCRLF(b byte) error {
	want := []byte("\r\n")
	if b != want[t.crlfPosition] {
		return fmt.Errorf("httpwire: chunk data is missing CRLF terminator")
	}
	t.crlfPosition++
	if t.crlfPosition == len(want) {
		t.state = chunkedReadingSize
	}
	return nil
}

func (t *chunkedRequestTracker) consumeTrailer(b byte) (bool, error) {
	t.trailers = append(t.trailers, b)
	if len(t.trailers) > maxBufferedRequestHeader {
		return false, fmt.Errorf("httpwire: chunk trailers exceed %d bytes", maxBufferedRequestHeader)
	}
	if bytes.Equal(t.trailers, []byte("\r\n")) ||
		(len(t.trailers) >= 4 && bytes.Equal(t.trailers[len(t.trailers)-4:], []byte("\r\n\r\n"))) {
		return true, nil
	}
	return false, nil
}

func boundedSliceLen(avail int, remaining int64) int {
	if avail <= 0 || remaining <= 0 {
		return 0
	}
	if remaining > math.MaxInt || remaining >= int64(avail) {
		return avail
	}
	return int(remaining)
}

func writeAll(writer io.Writer, data []byte) (int, error) {
	total := 0
	for len(data) > 0 {
		written, err := writer.Write(data)
		total += written
		if err != nil {
			return total, err
		}
		if written <= 0 {
			return total, io.ErrShortWrite
		}
		data = data[written:]
	}
	return total, nil
}
