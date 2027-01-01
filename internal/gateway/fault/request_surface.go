package fault

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/surface"
)

const exposedHeaders = "X-OLP-Reasoning-State, X-OLP-Cache, X-OLP-Capture, Age, X-OLP-Guardrails, X-Request-Id, Retry-After, X-Should-Retry, X-OLP-Delivery-Replay, X-OLP-Resource-ID, " +
	"X-OLP-Mutation-Status, X-Goog-Upload-URL, X-Goog-Upload-Status, X-Goog-Upload-Size-Received, " +
	"X-OLP-Attempts, X-OLP-Retries, X-OLP-Fallbacks, X-OLP-Fallback-Reason, X-OLP-Overhead-Duration-Ms, " +
	"X-OLP-Route-Revision, X-OLP-Provider, X-OLP-Upstream-Model, X-OLP-Cost, " +
	"x-ratelimit-limit-requests, x-ratelimit-remaining-requests, x-ratelimit-reset-requests, " +
	"x-ratelimit-limit-tokens, x-ratelimit-remaining-tokens, x-ratelimit-reset-tokens, " +
	"anthropic-ratelimit-requests-limit, anthropic-ratelimit-requests-remaining, anthropic-ratelimit-requests-reset, " +
	"anthropic-ratelimit-tokens-limit, anthropic-ratelimit-tokens-remaining, anthropic-ratelimit-tokens-reset"

const exposedHeadersAnthropic = exposedHeaders + ", Request-Id"

func RequestSurface(r *http.Request) string {
	if classified := surface.Of(r.URL.Path); classified.Inference {
		return classified.Name
	}
	return "openai"
}

func SetSurfaceRequestID(h http.Header, r *http.Request, id string) {
	if RequestSurface(r) == "anthropic" {
		h.Set("Request-Id", id)
	}
}

func ExposedHeaders(r *http.Request) string {
	if RequestSurface(r) == "anthropic" {
		return exposedHeadersAnthropic
	}
	return exposedHeaders
}
