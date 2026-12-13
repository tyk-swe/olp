package httpwire

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

var (
	ErrBodyTooLarge        = errors.New("httpwire: body exceeds size limit")
	ErrEncodingInvalid     = errors.New("httpwire: invalid content encoding")
	ErrEncodingUnsupported = errors.New("httpwire: unsupported content encoding")
)

const (
	minZstdDecoderMemory = 1 << 20
	maxZstdDecoderMemory = 128 << 20
)

func Decode(body io.Reader, contentEncoding string, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 {
		return nil, ErrBodyTooLarge
	}
	if body == nil {
		return nil, nil
	}
	encoding := normalizeEncoding(contentEncoding)
	if encoding == "" || encoding == "identity" {
		return readBounded(body, maxBytes, false)
	}
	decoder, err := OpenDecoder(body, encoding, maxBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = decoder.Close() }()
	return readBounded(decoder, maxBytes, true)
}

func OpenDecoder(body io.Reader, contentEncoding string, maxBytes int64) (io.ReadCloser, error) {
	if maxBytes < 0 {
		return nil, ErrBodyTooLarge
	}
	switch normalizeEncoding(contentEncoding) {
	case "", "identity":
		return io.NopCloser(body), nil
	case "gzip", "x-gzip":
		reader, err := gzip.NewReader(body)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrEncodingInvalid, err)
		}
		return reader, nil
	case "deflate":
		return openDeflateDecoder(body)
	case "br":
		return io.NopCloser(brotli.NewReader(body)), nil
	case "zstd":
		reader, err := zstd.NewReader(
			body,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxMemory(zstdDecoderMemory(maxBytes)),
		)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrEncodingInvalid, err)
		}
		return reader.IOReadCloser(), nil
	default:
		return nil, ErrEncodingUnsupported
	}
}

func normalizeEncoding(encoding string) string {
	trimmed := strings.ToLower(strings.TrimSpace(encoding))
	if !strings.Contains(trimmed, ",") {
		return trimmed
	}
	var active string
	for _, part := range strings.Split(trimmed, ",") {
		token := strings.TrimSpace(part)
		if token == "" || token == "identity" {
			continue
		}
		if active != "" {
			return trimmed
		}
		active = token
	}
	return active
}

func zstdDecoderMemory(maxBytes int64) uint64 {
	limit := max(maxBytes, minZstdDecoderMemory)
	if limit > maxZstdDecoderMemory {
		limit = maxZstdDecoderMemory
	}
	return uint64(limit)
}

func openDeflateDecoder(body io.Reader) (io.ReadCloser, error) {
	buffered := bufio.NewReader(body)
	header, err := buffered.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: %w", ErrEncodingInvalid, err)
	}
	if isZlibHeader(header) {
		reader, err := zlib.NewReader(buffered)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrEncodingInvalid, err)
		}
		return reader, nil
	}
	return flate.NewReader(buffered), nil
}

func isZlibHeader(header []byte) bool {
	if len(header) < 2 {
		return false
	}
	cmf := header[0]
	flg := header[1]
	return cmf&0x0f == 8 && (cmf>>4) <= 7 && (uint16(cmf)<<8|uint16(flg))%31 == 0
}

func readBounded(reader io.Reader, maxBytes int64, encoded bool) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		if encoded {
			return nil, fmt.Errorf("%w: %w", ErrEncodingInvalid, err)
		}
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, ErrBodyTooLarge
	}
	return data, nil
}
