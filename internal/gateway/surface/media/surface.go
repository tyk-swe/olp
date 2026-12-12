package media

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry              *kernel.Admission
	Plan               *kernel.Planner
	Execute            *kernel.Executor
	Settle             *kernel.Settlement
	ResolveSlotSecrets func(context.Context, *kernel.Run, routing.Slot, *routing.Provider, string) ([]byte, []byte, string, error)
	Log                *slog.Logger
}

type Deps struct {
	Transport *transport.Transport
	Jobs      *jobs.Service
	Store     *jobs.Store
}

type surface struct {
	kernel    Dependencies
	pinned    *resourcehttp.Service
	deps      *Deps
	spool     *staging.Spool
	admission *quota.Admission
}

type mediaHandler func(http.ResponseWriter, *http.Request, wire.Format)

type endpoint struct {
	family wire.Format
	serve  mediaHandler
}

func (e endpoint) Operation() string { return e.family.Operation() }

func (e endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.serve(w, r, e.family)
}

func Register(k Dependencies, service *resourcehttp.Service, mux *http.ServeMux, deps *Deps, spool *staging.Spool, admission *quota.Admission) {
	if deps == nil {
		return
	}
	s := surface{kernel: k, pinned: service, deps: deps, spool: spool, admission: admission}
	mux.Handle("POST /v1/images/generations", endpoint{wire.ImageGeneration, s.jsonHandler(media.DecodeImageGeneration)})
	mux.Handle("POST /v1/images/edits", endpoint{wire.ImageEdit, s.formHandler(media.DefaultImageUploadLimit, 33, media.DecodeImageEdit)})
	mux.Handle("POST /v1/images/variations", endpoint{wire.ImageVariation, s.formHandler(media.DefaultImageUploadLimit, 1, media.DecodeImageVariation)})
	mux.Handle("POST /v1/audio/speech", endpoint{wire.Speech, s.jsonHandler(media.DecodeSpeech)})
	mux.Handle("POST /v1/audio/transcriptions", endpoint{wire.Transcription, s.formHandler(media.DefaultAudioUploadLimit, 1, media.DecodeTranscription)})
	mux.Handle("POST /v1/audio/translations", endpoint{wire.Translation, s.formHandler(media.DefaultAudioUploadLimit, 1, media.DecodeTranslation)})
	mux.Handle("POST /v1/videos", endpoint{wire.VideoCreate, s.videoCreate})
	mux.Handle("GET /v1/videos", endpoint{wire.VideoList, s.videoList})
	mux.Handle("GET /v1/videos/{video_id}", endpoint{wire.VideoGet, s.videoGet})
	mux.Handle("GET /v1/videos/{video_id}/content", endpoint{wire.VideoContent, s.videoContent})
	mux.Handle("DELETE /v1/videos/{video_id}", endpoint{wire.VideoDelete, s.videoDelete})
}

func (s surface) jsonHandler(decode func([]byte) (*media.Request, *media.Error)) mediaHandler {
	return func(w http.ResponseWriter, r *http.Request, family wire.Format) {
		x, authority, admitted := s.kernel.Entry.EnterPrioritized(w, r, family)
		if !admitted {
			return
		}
		body, e := s.readJSONBody(w, r)
		if e != nil {
			s.kernel.Entry.Gate.Release(r.Context())
			s.kernel.Entry.Refuse(x, w, e)
			return
		}
		request, failure := decode(body)
		if failure != nil {
			s.kernel.Entry.Gate.Release(r.Context())
			s.kernel.Entry.Refuse(x, w, mediaError(failure))
			return
		}
		defer s.kernel.Entry.Gate.Release(r.Context())
		sized := estimate.HeuristicBytesTokens(len(body))
		s.serveMedia(r.Context(), w, x, authority, request, &sized)
	}
}

func (s surface) readJSONBody(w http.ResponseWriter, r *http.Request) ([]byte, *fault.Error) {
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(kernel.RequestBodyTimeout)); err != nil {
		return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The request could not be read.")
	}
	body, e := s.kernel.Entry.Gate.ReadBody(r)
	if e != nil {
		return nil, e
	}
	_ = rc.SetReadDeadline(time.Time{})
	return body, nil
}

func (s surface) formHandler(maxFileBytes int64, maxFiles int, decode func(*staging.Form) (*media.Request, *media.Error)) mediaHandler {
	return func(w http.ResponseWriter, r *http.Request, family wire.Format) {
		x, authority, admitted := s.kernel.Entry.EnterPrioritized(w, r, family)
		if !admitted {
			return
		}
		form, e := s.pinned.ParseMultipartForm(w, r, authority.ID, maxFileBytes, maxFiles)
		if e != nil {
			s.kernel.Entry.Gate.Release(r.Context())
			s.kernel.Entry.Refuse(x, w, e)
			return
		}
		request, failure := decode(form)
		if failure != nil {
			form.Cleanup()
			s.kernel.Entry.Gate.Release(r.Context())
			s.kernel.Entry.Refuse(x, w, mediaError(failure))
			return
		}
		defer s.kernel.Entry.Gate.Release(r.Context())
		form.Disarm()
		s.serveMedia(r.Context(), w, x, authority, request, nil)
	}
}

func (s surface) videoCreate(w http.ResponseWriter, r *http.Request, family wire.Format) {
	x, authority, admitted := s.kernel.Entry.EnterPrioritized(w, r, family)
	if !admitted {
		return
	}
	form, request, e := s.readVideoCreate(w, r, authority)
	if e != nil {
		s.kernel.Entry.Gate.Release(r.Context())
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	s.createVideoJob(w, r, x, authority, form, request)
}
