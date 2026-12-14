package media

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

type VideoCreate struct {
	Prompt   string
	Seconds  *string
	Size     *string
	InputRef *staging.Part
}

func (VideoCreate) Operation() Operation { return OpVideoCreate }
func (VideoCreate) streaming() bool      { return false }
func (p VideoCreate) uploads() []staging.Part {
	if p.InputRef == nil {
		return nil
	}
	return []staging.Part{*p.InputRef}
}

func (p VideoCreate) Duration() string { return ptr.Or(p.Seconds, "4") }

func validVideoSeconds(value string) bool {
	n, err := strconv.Atoi(value)
	return err == nil && n >= 1 && n <= 60
}

func validVideoSize(value string) bool {
	w, h, ok := parseDimensions(value)
	return ok && w >= 64 && h >= 64 && w <= 4096 && h <= 4096
}

func DecodeVideoCreate(form *staging.Form) (*Request, *Error) {
	route := form.Required("model")
	p := VideoCreate{Prompt: form.Required("prompt"), InputRef: form.TakeSingleFile("input_reference"), Seconds: form.Optional("seconds"), Size: form.Optional("size")}
	extra, failure := formExtensions(form)
	switch {
	case failure != nil:
		return nil, failure
	case p.Prompt == "" || len(p.Prompt) > MaxVideoPromptLength:
		return nil, invalidMedia("The video prompt must contain 1 to 32000 bytes.")
	case p.Seconds != nil && !validVideoSeconds(*p.Seconds):
		return nil, invalidMedia("The video seconds must be a whole number between 1 and 60.")
	case p.Size != nil && !validVideoSize(*p.Size):
		return nil, invalidMedia("The video size must use WxH dimensions between 64 and 4096.")
	case p.InputRef != nil && p.InputRef.ContentType != "" &&
		!strings.EqualFold(p.InputRef.ContentType, "application/octet-stream") &&
		!strings.HasPrefix(strings.ToLower(p.InputRef.ContentType), "image/"):
		return nil, invalidMedia("The video input_reference must be an image file.")
	}
	return formRequest(form, route, p, extra)
}

func encodeVideoCreate(r *Request, p VideoCreate, _ connectors.Config, model string) (*UpstreamCall, *Error) {
	fields := textValue(nil, "model", model)
	fields = textValue(fields, "prompt", p.Prompt)
	fields = textField(fields, "seconds", p.Seconds)
	fields = textField(fields, "size", p.Size)
	if p.InputRef != nil {
		fields = append(fields, staging.Field{Name: "input_reference", Value: *p.InputRef})
	}
	return &UpstreamCall{Method: http.MethodPost, Endpoint: Path{Path: "videos"}, Accept: "application/json",
		Body: FormBody(extraFields(fields, r.formExtra)), Response: VideoJobReply{}, Ambiguous: true}, nil
}

type JobCall interface {
	Operation() Operation
	Upstream() string
}

type VideoGet struct{ ID string }

type VideoContent struct{ ID, Variant string }

type VideoDelete struct{ ID string }

func (VideoGet) Operation() Operation     { return OpVideoGet }
func (VideoContent) Operation() Operation { return OpVideoContent }
func (VideoDelete) Operation() Operation  { return OpVideoDelete }
func (j VideoGet) Upstream() string       { return j.ID }
func (j VideoContent) Upstream() string   { return j.ID }
func (j VideoDelete) Upstream() string    { return j.ID }

func (j VideoGet) reply(decode func([]byte) (*VideoJobResult, *Error)) VideoJobReply {
	return VideoJobReply{Decode: func(body []byte) (*VideoJobResult, *Error) {
		result, failure := decode(body)
		if failure != nil {
			return nil, failure
		}
		if result.ID != j.ID {
			return nil, ProtocolError("The provider returned an unexpected video identity.")
		}
		return result, nil
	}}
}

func encodeVideoGet(job VideoGet) (*UpstreamCall, *Error) {
	path, failure := VideoJobPath(job.ID, "")
	if failure != nil {
		return nil, failure
	}
	return &UpstreamCall{Method: http.MethodGet, Endpoint: Path{Path: path}, Accept: "application/json", Response: job.reply(DecodeVideoObject)}, nil
}

func encodeVideoDelete(job VideoDelete) (*UpstreamCall, *Error) {
	path, failure := VideoJobPath(job.ID, "")
	if failure != nil {
		return nil, failure
	}
	return &UpstreamCall{Method: http.MethodDelete, Endpoint: Path{Path: path}, Accept: "application/json", Response: VideoDeletedReply{ID: job.ID}, Ambiguous: true}, nil
}

func encodeVideoContent(job VideoContent) (*UpstreamCall, *Error) {
	path, failure := VideoJobPath(job.ID, "content")
	if failure != nil {
		return nil, failure
	}
	query := url.Values{}
	if job.Variant != "" {
		query.Set("variant", job.Variant)
	}
	return &UpstreamCall{Method: http.MethodGet, Endpoint: Path{Path: path, Query: query}, Accept: "*/*", Response: VideoContentReply{}}, nil
}

func (r *Request) VideoSeconds() (string, bool) {
	video, ok := r.params.(VideoCreate)
	return video.Duration(), ok
}
