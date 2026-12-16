package httpwire

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
)

func AcceptedCoding(header string, hasBr, hasGzip bool) string {
	qualities := map[string]float64{}
	for entry := range strings.SplitSeq(header, ",") {
		coding, parameters, _ := strings.Cut(entry, ";")
		name := strings.ToLower(strings.TrimSpace(coding))
		if name == "br" || name == "gzip" || name == "*" {
			qualities[name] = codingQuality(parameters)
		}
	}
	quality := func(name string, available bool) float64 {
		if !available {
			return 0
		}
		if q, listed := qualities[name]; listed {
			return q
		}
		return qualities["*"]
	}
	br, gz := quality("br", hasBr), quality("gzip", hasGzip)
	if br > 0 && br >= gz {
		return "br"
	}
	if gz > 0 {
		return "gzip"
	}
	return ""
}

func codingQuality(parameters string) float64 {
	for parameter := range strings.SplitSeq(parameters, ";") {
		key, value, found := strings.Cut(parameter, "=")
		if found && strings.EqualFold(strings.TrimSpace(key), "q") {
			q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err == nil && q >= 0 && q <= 1 {
				return q
			}
			return 0
		}
	}
	return 1
}

func ResponseCoding(r *http.Request) string {
	return AcceptedCoding(strings.Join(r.Header.Values("Accept-Encoding"), ","), true, true)
}

type compressor interface {
	io.WriteCloser
	Reset(io.Writer)
}

var (
	brotliWriters = sync.Pool{New: func() any { return brotli.NewWriterLevel(io.Discard, 4) }}
	gzipWriters   = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}
)

type EncodedBody struct {
	Data   []byte
	Coding string
}

func Compress(data []byte, coding string) EncodedBody {
	plain := EncodedBody{Data: data}
	if len(data) < 1024 {
		return plain
	}
	var pool *sync.Pool
	switch coding {
	case "br":
		pool = &brotliWriters
	case "gzip":
		pool = &gzipWriters
	default:
		return plain
	}
	var buf bytes.Buffer
	writer, ok := pool.Get().(compressor)
	if !ok {
		return plain
	}
	writer.Reset(&buf)
	_, writeErr := writer.Write(data)
	closeErr := writer.Close()
	writer.Reset(io.Discard)
	pool.Put(writer)
	if writeErr != nil || closeErr != nil || buf.Len() >= len(data) {
		return plain
	}
	return EncodedBody{Data: buf.Bytes(), Coding: coding}
}

func (body EncodedBody) Write(w http.ResponseWriter, r *http.Request, status int) error {
	if body.Coding != "" {
		w.Header().Set("Content-Encoding", body.Coding)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body.Data)))
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return nil
	}
	_, err := w.Write(body.Data)
	return err
}

func ContentETag(data []byte) string {
	return fmt.Sprintf(`W/"%x"`, sha256.Sum256(data))
}

func IfNoneMatch(header, etag string) bool {
	if etag == "" {
		return false
	}
	list := strings.TrimSpace(header)
	if list == "*" {
		return true
	}
	target := strings.TrimPrefix(etag, "W/")
	for list != "" {
		entry := strings.TrimLeft(list, " \t,")
		opaque, quoted := strings.CutPrefix(strings.TrimPrefix(entry, "W/"), `"`)
		tag, rest, closed := strings.Cut(opaque, `"`)
		if !quoted || !closed {
			return false
		}
		tail := strings.TrimLeft(rest, " \t")
		if tail != "" && tail[0] != ',' {
			return false
		}
		if target == `"`+tag+`"` {
			return true
		}
		list = tail
	}
	return false
}
