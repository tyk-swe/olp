package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

const multipartParseDeadline = 60 * time.Second

func (s *Server) ParseMultipartForm(w http.ResponseWriter, r *http.Request, keyID string, maxFileBytes int64, maxFiles int) (*staging.Form, *fault.Error) {
	limit := s.Config.MaxMediaBodyBytes
	if r.ContentLength > limit {
		return nil, ingress.BodyTooLarge()
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(multipartParseDeadline)); err != nil {
		return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The request could not be read.")
	}
	defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	lease := s.deps.Uploads.TryAdmit(keyID, min(limit, maxFileBytes*int64(maxFiles)))
	form, failure := staging.ParseMultipart(r.Context(), r, s.deps.Staging, lease, maxFileBytes, maxFiles)
	if failure != nil {
		return nil, fault.StagingError(failure)
	}
	return form, nil
}

func (s *Server) writeMultipartFile(form *multipart.Writer, file *staging.Part) error {
	opened, err := s.deps.Staging.Open(file.Handle)
	if err != nil {
		return fmt.Errorf("%w: %w", errPinnedUploadRead, err)
	}
	defer func() { _ = opened.File.Close() }()
	name := opened.Filename
	if name == "" {
		name = "upload"
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, stateQuote(name)))
	contentType := opened.Artifact.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	header.Set("Content-Type", contentType)
	part, err := form.CreatePart(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(part, PinnedUploadSource{opened.File})
	return err
}

func (s *Server) UploadMultipart(ctx context.Context, x *Call, p *Pin, endpoint, purpose string, extra map[string]string, file *staging.Part, fileFirst bool) (*PinnedResponse, *AttemptFailure) {
	pipeR, pipeW := io.Pipe()
	form := multipart.NewWriter(pipeW)
	sendDone := make(chan struct{})
	var sendErr error
	finishSend := func(err error) {
		sendErr = err
		close(sendDone)
	}
	go func() {
		failure := func(err error) error {
			pipeW.CloseWithError(err)
			return err
		}
		defer panics.Recover(s.Log, "multipart upload", func(err error) { finishSend(failure(err)) })
		if purpose != "" && fileFirst {
			if err := s.writeMultipartFile(form, file); err != nil {
				finishSend(failure(err))
				return
			}
		}
		if purpose != "" {
			if err := form.WriteField("purpose", purpose); err != nil {
				finishSend(failure(err))
				return
			}
		}
		for name, value := range extra {
			if err := form.WriteField(name, value); err != nil {
				finishSend(failure(err))
				return
			}
		}
		if purpose == "" || !fileFirst {
			if err := s.writeMultipartFile(form, file); err != nil {
				finishSend(failure(err))
				return
			}
		}
		if err := form.Close(); err != nil {
			finishSend(failure(err))
			return
		}
		finishSend(pipeW.Close())
	}()
	defer func() {
		_ = pipeR.CloseWithError(io.ErrClosedPipe)
		<-sendDone
	}()
	exchange := s.beginPinned(ctx, x, p, http.MethodPost)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, pipeR)
	if err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("User-Agent", "olp/gateway")
	req.Header.Set("Accept", "application/json")
	if err := s.applySlotCredential(ctx, x, req, p.Provider.Connector(), p.Slot, nil, &p.Provider, p.Model); err != nil {
		return nil, exchange.fail(ClassCredential, nil)
	}
	maps.Copy(req.Header, x.PinnedHeaders)
	resp, failure := s.doPinnedRequest(ctx, p, exchange, req, openai.ParseErrorBody)
	// A provider can respond before consuming the body. Keep its rejection as
	// authoritative; only successful headers with an incomplete upload are invalid.
	_ = pipeR.CloseWithError(io.ErrClosedPipe)
	<-sendDone
	if failure != nil {
		if failure.Status == 0 && errors.Is(sendErr, errPinnedUploadRead) {
			exchange.fact().LocalRefusal = true
		}
		return nil, failure
	}
	if sendErr != nil {
		exchange.fact().LocalRefusal = errors.Is(sendErr, errPinnedUploadRead)
		_ = resp.Body.Close()
		return nil, exchange.fail(exchange.state.classify(sendErr, false), nil)
	}
	return resp, nil
}

var stateQuoteReplacer = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "", "\x00", "").Replace

func stateQuote(value string) string { return stateQuoteReplacer(value) }
