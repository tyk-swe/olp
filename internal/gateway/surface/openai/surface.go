package openai

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

type RetainedHooks struct {
	DigestBody func(e retained.Endpoint, slug string, body []byte, contentType string) ([]byte, *fault.Error)
	Dispatch   func(w http.ResponseWriter, r *http.Request, req resourcehttp.RetainedDispatchRequest) int
}

type surface struct {
	kernel     *kernel.Server
	pinned     *resourcehttp.Service
	store      *resources.Store
	contracts  *resources.ContractStore
	lifecycle  *resources.LifecycleStore
	gemini     *resources.GeminiStore
	spool      *staging.Spool
	batches    *batches.Store
	lineDigest func(string) ([]byte, bool)
	retained   RetainedHooks
}

func New(k *kernel.Server, service *resourcehttp.Service, store *resources.Store, contracts *resources.ContractStore,
	lifecycle *resources.LifecycleStore, gemini *resources.GeminiStore, spool *staging.Spool, batches *batches.Store, hooks RetainedHooks) *surface {
	return &surface{
		kernel: k, pinned: service, store: store, contracts: contracts, lifecycle: lifecycle, gemini: gemini, spool: spool, batches: batches,
		lineDigest: batch.LineDigest(k.Digester), retained: hooks,
	}
}

func (s *surface) Register(mux *http.ServeMux, catalog *models.Handler, traceStore *traces.Store) {
	k := s.kernel
	mux.Handle("POST /v1/delegations", newDelegationHandler(delegationDeps{
		Gate:  k.Gate,
		Keys:  k.Runtime,
		Begin: func(w http.ResponseWriter, r *http.Request) { k.Entry.BeginRelease(w, r) },
	}))
	mux.Handle("POST /v1/traces", traces.New(k.Runtime, k.Config.TrustedProxies, traceStore))
	mux.HandleFunc("POST /v1/chat/completions", k.Inference.InferenceHandler(wire.Chat, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/responses", k.Inference.InferenceHandler(wire.Responses, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/completions", k.Inference.InferenceHandler(wire.Completions, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/decisions", k.Inference.InferenceHandler(wire.Decisions, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/ocr", k.Inference.InferenceHandler(wire.OCR, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/search", k.Inference.InferenceHandler(wire.Search, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/systemone", k.Inference.InferenceHandler(wire.SystemOne, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/responses/input_tokens", k.Inference.InferenceHandler(wire.InputTokens, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/embeddings", k.Inference.InferenceHandler(wire.Embeddings, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/rerank", k.Inference.InferenceHandler(wire.Rerank, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /v1/moderations", k.Inference.InferenceHandler(wire.Moderation, kernel.InferenceOptions{}))
	mux.HandleFunc("GET /v1/models", catalog.List)
	mux.HandleFunc("GET /v1/models/{model}", catalog.Get)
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
