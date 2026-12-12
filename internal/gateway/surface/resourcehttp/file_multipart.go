package resourcehttp

import (
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

const multipartParseDeadline = 60 * time.Second

func (s *Service) ParseMultipartForm(w http.ResponseWriter, r *http.Request, keyID string, maxFileBytes int64, maxFiles int) (*staging.Form, *fault.Error) {
	limit := s.kernel.Entry.Config.MaxMediaBodyBytes
	if r.ContentLength > limit {
		return nil, ingress.BodyTooLarge()
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(multipartParseDeadline)); err != nil {
		return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The request could not be read.")
	}
	defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	lease := s.uploads.TryAdmit(keyID, min(limit, maxFileBytes*int64(maxFiles)))
	form, failure := staging.ParseMultipart(r.Context(), r, s.spool, lease, maxFileBytes, maxFiles)
	if failure != nil {
		return nil, fault.StagingError(failure)
	}
	return form, nil
}

func (s *Service) writeMultipartFile(form *multipart.Writer, file *staging.Part) error {
	opened, err := s.spool.Open(file.Handle)
	if err != nil {
		return kernel.PinnedUploadReadError(err)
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
	_, err = io.Copy(part, kernel.PinnedUploadSource{Reader: opened.File})
	return err
}

func (s *Service) UploadMultipart(ctx context.Context, x *kernel.Run, p *kernel.Pin, endpoint, purpose string, extra map[string]string, file *staging.Part, fileFirst bool) (*kernel.PinnedResponse, *kernel.AttemptFailure) {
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
		defer panics.Recover(s.kernel.Log, "multipart upload", func(err error) { finishSend(failure(err)) })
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
	return s.kernel.Retained.PinnedUpload(ctx, x, p, endpoint, form.FormDataContentType(), pipeR, func() error {
		_ = pipeR.CloseWithError(io.ErrClosedPipe)
		<-sendDone
		return sendErr
	})
}

var stateQuoteReplacer = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "", "\x00", "").Replace

func stateQuote(value string) string { return stateQuoteReplacer(value) }
