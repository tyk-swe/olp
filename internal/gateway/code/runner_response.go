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
		return &sseFrameReader{decoder: sse.NewRawDecoder(reader, wire.MaxBody), transform: runnerFrame}, nil
	}
	data, err := io.ReadAll(io.LimitReader(reader, wire.MaxBody+1))
	if err != nil || len(data) > wire.MaxBody || !validRunnerPayload(data) {
		return nil, code.Refuse(502, "code_upstream_invalid")
	}
	return bytes.NewReader(data), nil
}

type sseFrameReader struct {
	transform func(sse.RawFrame) ([]byte, error)
	decoder   *sse.RawDecoder
	pending   bytes.Reader
	err       error
}

func (s *sseFrameReader) Read(dst []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if s.pending.Len() == 0 {
		frame, err := s.decoder.Next()
		if err != nil {
			return 0, err
		}
		data, err := s.transform(frame)
		if err != nil {
			s.err = err
			return 0, err
		}
		s.pending.Reset(data)
	}
	return s.pending.Read(dst)
}

func runnerFrame(frame sse.RawFrame) ([]byte, error) {
	if !validRunnerFrame(frame) {
		return nil, code.Refuse(502, "code_upstream_invalid")
	}
	return frame.Bytes, nil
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
	doc, err := oif.ParseJSON(data, oif.Limits{AllowDuplicateKeys: true, MaxBytes: wire.MaxBody})
	if err != nil {
		return false
	}
	root := doc.Root()
	return root.Kind() == oif.Object && !isFailureDocument(root, false)
}

func isFailureDocument(root oif.Value, includeIncomplete bool) bool {
	kind, _ := root.Lookup("type")
	name, _ := kind.Text()
	if name == "error" || name == "response.failed" || includeIncomplete && name == "response.incomplete" {
		return true
	}
	response, _ := root.Lookup("response")
	for _, object := range []oif.Value{root, response} {
		if failure, present := object.Lookup("error"); present && failure.Kind() != oif.Null {
			return true
		}
	}
	return false
}
