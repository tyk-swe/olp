package code

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"mime"
	"net/http"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

func (end *attemptResult) runnerResponse(ctx context.Context, observer nativeResponseObserver, response *http.Response) (http.Response, error) {
	status := response.StatusCode
	if status >= 400 && status <= 599 {
		observer.response(ctx, status, nil)
		end.terminal = true
		return http.Response{}, code.Refuse(status, "code_upstream_rejected")
	}
	if status < 200 || status >= 300 || !callerAcceptsEncoding("", response.Header.Get("Content-Encoding")) {
		return http.Response{}, code.Refuse(502, "code_upstream_invalid")
	}
	media, _, err := mime.ParseMediaType(cmp.Or(response.Header.Get("Content-Type"), "application/json"))
	if err != nil || media != "application/json" && media != "text/event-stream" {
		return http.Response{}, code.Refuse(502, "code_upstream_invalid")
	}
	headers := http.Header{"Content-Type": {media}}
	observer.response(ctx, status, headers)
	body, err := runnerBody(response.Body, media)
	if err != nil {
		return http.Response{}, err
	}
	return http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(body)}, nil
}

func runnerBody(reader io.Reader, media string) (io.Reader, error) {
	if media == "text/event-stream" {
		return &runnerStream{decoder: sse.NewRawDecoder(reader, wire.MaxBody)}, nil
	}
	data, err := io.ReadAll(io.LimitReader(reader, wire.MaxBody+1))
	if err != nil || len(data) > wire.MaxBody || !validRunnerPayload(data) {
		return nil, code.Refuse(502, "code_upstream_invalid")
	}
	return bytes.NewReader(data), nil
}

type runnerStream struct {
	decoder *sse.RawDecoder
	pending bytes.Reader
	err     error
}

func (s *runnerStream) Read(dst []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if s.pending.Len() == 0 {
		frame, err := s.decoder.Next()
		if err != nil {
			return 0, err
		}
		if !validRunnerFrame(frame) {
			s.err = code.Refuse(502, "code_upstream_invalid")
			return 0, s.err
		}
		s.pending.Reset(frame.Bytes)
	}
	return s.pending.Read(dst)
}

func validRunnerFrame(frame sse.RawFrame) bool {
	if bytes.Contains(frame.Bytes, []byte("event:")) {
		for line := range bytes.FieldsFuncSeq(frame.Bytes, func(r rune) bool { return r == '\r' || r == '\n' }) {
			value, found := bytes.CutPrefix(bytes.TrimPrefix(line, []byte("\uFEFF")), []byte("event:"))
			if found && bytes.Equal(bytes.TrimSpace(value), []byte("error")) {
				return false
			}
		}
	}
	return len(frame.Data) == 0 || frame.HasData && (bytes.Equal(bytes.TrimSpace(frame.Data), []byte("[DONE]")) || validRunnerPayload(frame.Data))
}

func validRunnerPayload(data []byte) bool {
	doc, err := oif.ParseJSON(data, oif.Limits{MaxBytes: wire.MaxBody})
	if err != nil {
		return false
	}
	root := doc.Root()
	if root.Kind() != oif.Object {
		return false
	}
	kind, _ := root.Lookup("type")
	name, _ := kind.Text()
	if name == "error" || name == "response.failed" {
		return false
	}
	response, _ := root.Lookup("response")
	for _, object := range []oif.Value{root, response} {
		if failure, present := object.Lookup("error"); present && failure.Kind() != oif.Null {
			return false
		}
	}
	return true
}
