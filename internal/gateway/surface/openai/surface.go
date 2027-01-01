package openai

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/logs"
	"github.com/tyk-swe/olp/internal/gateway/modelpath"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry                    *kernel.Admission
	CheckRouteFidelity       func(context.Context, *routing.Route) *fault.Error
	Settle                   *kernel.Settlement
	Limits                   func(authority.Authority, *kernel.Pin, *routing.Route) *fault.Error
	Retained                 *kernel.Retained
	Infer                    func(wire.Format, kernel.InferenceOptions) http.HandlerFunc
	AuthorizeContinuation    func(context.Context, *kernel.Run, *resources.Resource, *refs.StoredContinuation) *fault.Error
	WriteContinuationPayload func(http.ResponseWriter, *kernel.Run, []byte) error
	Egress                   *egress.Policy
	Refs                     *refs.Service
	Digester                 kernel.Digester
	Runtime                  consumer.Authenticator
	LogStore                 *logs.Store
	Log                      *slog.Logger
}

type Stores struct {
	Pinned    *resourcehttp.Service
	Resources *resources.Store
	Contracts *resources.ContractStore
	Lifecycle *resources.LifecycleStore
	Gemini    *resources.GeminiStore
	Spool     *staging.Spool
	Batches   *batches.Store
}

type RetainedHooks struct {
	DigestBody func(e retained.Endpoint, slug string, body []byte, contentType string) ([]byte, *fault.Error)
	Dispatch   func(w http.ResponseWriter, r *http.Request, req resourcehttp.RetainedDispatchRequest) int
}

type surface struct {
	kernel         Dependencies
	pinned         *resourcehttp.Service
	store          *resources.Store
	contracts      *resources.ContractStore
	lifecycle      *resources.LifecycleStore
	gemini         *resources.GeminiStore
	spool          *staging.Spool
	batches        *batches.Store
	lineDigest     func(string) ([]byte, bool)
	retained       RetainedHooks
	onSpoolOpen    func(staging.Handle)
	parseBatchLine func([]byte, oif.Limits) (oif.Document, error)
	onHoldRelease  func()
}

func (s surface) openSpool(handle staging.Handle) (*staging.Opened, error) {
	if s.onSpoolOpen != nil {
		s.onSpoolOpen(handle)
	}
	return s.spool.Open(handle)
}

func (s surface) parseBatchDocument(data []byte, limits oif.Limits) (oif.Document, error) {
	if s.parseBatchLine != nil {
		return s.parseBatchLine(data, limits)
	}
	return oif.ParseJSON(data, limits)
}

func (s surface) batchLineDigest() func(string) ([]byte, bool) {
	if s.lineDigest != nil {
		return s.lineDigest
	}
	return batch.LineDigest(s.kernel.Digester)
}

func New(k Dependencies, stores Stores, hooks RetainedHooks) *surface {
	return &surface{
		kernel: k, pinned: stores.Pinned, store: stores.Resources, contracts: stores.Contracts,
		lifecycle: stores.Lifecycle, gemini: stores.Gemini, spool: stores.Spool, batches: stores.Batches,
		lineDigest: batch.LineDigest(k.Digester), retained: hooks,
	}
}

func (s *surface) Register(mux *http.ServeMux, catalog *models.Handler, traceStore *traces.Store) {
	k := s.kernel
	mux.Handle("POST /v1/delegations", newDelegationHandler(delegationDeps{
		Gate:  k.Entry.Gate,
		Keys:  k.Runtime,
		Begin: func(w http.ResponseWriter, r *http.Request) { k.Entry.BeginRelease(w, r) },
	}))
	mux.Handle("POST /v1/traces", traces.New(k.Runtime, k.Entry.Config.TrustedProxies, traceStore))
	mux.Handle("POST /v1/logs", logs.New(k.Runtime, k.Entry.Config.TrustedProxies, k.LogStore))
	mux.HandleFunc("POST /v1/chat/completions", k.Infer(wire.Chat, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/responses", k.Infer(wire.Responses, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/completions", k.Infer(wire.Completions, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/decisions", k.Infer(wire.Decisions, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/ocr", k.Infer(wire.OCR, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/search", k.Infer(wire.Search, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/systemone", k.Infer(wire.SystemOne, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/responses/input_tokens", k.Infer(wire.InputTokens, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/embeddings", k.Infer(wire.Embeddings, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/rerank", k.Infer(wire.Rerank, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/moderations", k.Infer(wire.Moderation, kernel.InferenceOptions{}))
	mux.HandleFunc("GET /v1/models", catalog.List)
	mux.HandleFunc("GET /v1/models/{model...}", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := modelpath.ParseSlug(r.PathValue("model"))
		if !ok {
			k.Entry.Unknown(w, r)
			return
		}
		r.SetPathValue("model", slug)
		catalog.Get(w, r)
	})
	mux.HandleFunc("OPTIONS /v1/", k.Entry.Preflight)
	mux.HandleFunc("/v1/", k.Entry.Unknown)

	if s.store == nil {
		return
	}
	if s.spool != nil {
		mux.HandleFunc("POST /v1/files", s.uploadFile)
		mux.HandleFunc("GET /v1/files", s.listFiles)
		mux.HandleFunc("GET /v1/files/{id}", s.getFile)
		mux.HandleFunc("DELETE /v1/files/{id}", s.deleteFile)
		mux.HandleFunc("GET /v1/files/{id}/content", s.fileContent)
		mux.HandleFunc("POST /v1/batches", s.createBatch)
		mux.HandleFunc("GET /v1/batches", s.listBatches)
		mux.HandleFunc("GET /v1/batches/{id}", s.getBatch)
		mux.HandleFunc("POST /v1/batches/{id}/cancel", s.cancelBatch)
	}
	if s.contracts.Encrypted() {
		mux.HandleFunc("GET /v1/continuations/{id}", s.recoverContinuation)
		mux.HandleFunc("GET /v1/continuation-submissions/{submission}", s.recoverContinuation)
	}
	mux.HandleFunc("GET /v1/responses/{id}", s.getResponse)
	mux.HandleFunc("DELETE /v1/responses/{id}", s.deleteResponse)
	mux.HandleFunc("POST /v1/responses/{id}/cancel", s.cancelResponse)
	mux.HandleFunc("GET /v1/responses/{id}/input_items", s.responseInputItems)
}
