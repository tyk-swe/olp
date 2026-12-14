package code

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/panics"
)

type paidUsageObservation struct {
	usage    *wire.Usage
	complete bool
}

type paidUsageWriter struct{ writer *io.PipeWriter }

func (w paidUsageWriter) Write(data []byte) (int, error) {
	_, _ = w.writer.Write(data)
	return len(data), nil
}

func (a *paidAttempt) meterPaidResponse(response *http.Response) (io.Reader, func()) {
	reader, writer := io.Pipe()
	observed := make(chan paidUsageObservation, 1)
	streaming := strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream")
	encoding := response.Header.Get("Content-Encoding")
	go func() {
		defer func() { _ = reader.Close() }()
		defer panics.Recover(a.forwarder.log, "paid usage meter", func(error) { observed <- paidUsageObservation{} })
		observed <- readPaidUsage(reader, a.family, streaming, encoding, a.route.Slug)
	}()
	return io.TeeReader(response.Body, paidUsageWriter{writer: writer}), func() {
		_ = writer.Close()
		result := <-observed
		a.usage = result.usage
		a.usageComplete = result.complete
	}
}

func readPaidUsage(reader io.Reader, family wire.Format, streaming bool, encoding, route string) paidUsageObservation {
	if streaming && (encoding == "" || encoding == "identity") {
		completion, err := protocols.Stream(family, family, reader, codewire.MaxBody, route, func([]byte) error { return nil })
		if completion == nil {
			return paidUsageObservation{}
		}
		return paidUsageObservation{usage: completion.Usage, complete: err == nil && completion.UsageComplete}
	}
	body, err := io.ReadAll(io.LimitReader(reader, codewire.MaxBody+1))
	if err != nil || len(body) > codewire.MaxBody {
		return paidUsageObservation{}
	}
	decoded, err := codewire.Decode(body, encoding, codewire.MaxBody)
	if err != nil {
		return paidUsageObservation{}
	}
	if streaming {
		return readPaidUsage(bytes.NewReader(decoded), family, true, "", route)
	}
	completion, err := protocols.Decode(family, family, decoded, route, "")
	if completion == nil {
		return paidUsageObservation{}
	}
	return paidUsageObservation{usage: completion.Usage, complete: err == nil && completion.Usage != nil}
}

func (a *paidAttempt) safePaidResponse(response *http.Response) (*http.Response, error) {
	streaming := strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream")
	encoding := response.Header.Get("Content-Encoding")
	if a.runner != nil || response.StatusCode < 400 && (!streaming || encoding != "" && encoding != "identity") {
		return response, nil
	}
	if streaming && response.StatusCode < 400 {
		reader, writer := io.Pipe()
		go func() {
			defer panics.Recover(a.forwarder.log, "paid stream scrub", func(err error) { _ = writer.CloseWithError(err) })
			_ = writer.CloseWithError(a.scrubPaidStream(response.Body, writer))
		}()
		safe := *response
		safe.Header = response.Header.Clone()
		safe.Header.Del("Content-Length")
		safe.ContentLength = -1
		safe.Body = reader
		return &safe, nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, codewire.MaxBody+1))
	if err != nil || len(raw) > codewire.MaxBody {
		return nil, code.Refuse(502, "code_upstream_error_invalid")
	}
	decoded, err := codewire.Decode(raw, response.Header.Get("Content-Encoding"), codewire.MaxBody)
	if err != nil {
		return nil, code.Refuse(502, "code_upstream_error_invalid")
	}
	scrubbed, err := a.scrubPaidError(decoded, response.StatusCode >= 400)
	if err != nil {
		return nil, code.Refuse(502, "code_upstream_error_invalid")
	}
	safe := *response
	safe.Body = io.NopCloser(bytes.NewReader(raw))
	if !bytes.Equal(scrubbed, decoded) {
		safe.Header = response.Header.Clone()
		safe.Header.Del("Content-Encoding")
		safe.Header.Del("Content-Length")
		safe.ContentLength = int64(len(scrubbed))
		safe.Body = io.NopCloser(bytes.NewReader(scrubbed))
	}
	return &safe, nil
}

func (a *paidAttempt) scrubPaidError(data []byte, failed bool) ([]byte, error) {
	doc, err := oif.ParseJSON(data, oif.Limits{MaxBytes: codewire.MaxBody})
	if err != nil {
		if !failed {
			return data, nil
		}
		return []byte(a.sensitive.Redact(string(data))), nil
	}
	_, hasError := doc.Root().Lookup("error")
	kind, _ := doc.Root().Lookup("type")
	text, _ := kind.Text()
	if !failed && !hasError && text != "error" && text != "response.failed" && text != "response.incomplete" {
		return data, nil
	}
	scrubbed, err := fault.RedactNativeFailureDocument(doc, a.sensitive)
	if err != nil {
		return nil, err
	}
	return scrubbed.Bytes(), nil
}

func (a *paidAttempt) scrubPaidStream(reader io.Reader, writer io.Writer) error {
	var pending bytes.Buffer
	decoder := sse.NewRawDecoder(io.TeeReader(reader, &pending), codewire.MaxBody)
	for {
		frame, readErr := decoder.Next()
		if readErr != nil {
			if _, writeErr := writer.Write(pending.Bytes()); writeErr != nil {
				return writeErr
			}
			if readErr == io.EOF {
				return nil
			}
			_, copyErr := io.Copy(writer, reader)
			return copyErr
		}
		pending.Next(len(frame.Bytes))
		raw, err := a.scrubPaidFrame(frame)
		if err != nil {
			return err
		}
		if _, err := writer.Write(raw); err != nil {
			return err
		}
	}
}

func (a *paidAttempt) scrubPaidFrame(frame sse.RawFrame) ([]byte, error) {
	data, err := a.scrubPaidError(frame.Data, false)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(data, frame.Data) {
		return frame.Bytes, nil
	}
	return frame.ReplaceData(0, len(frame.Data), data)
}
