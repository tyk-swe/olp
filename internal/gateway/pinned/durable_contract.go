package pinned

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Service) DurableExpiry(provider *time.Time) *time.Time {
	expires := s.kernel.Now().Add(resources.DurableLifetime - time.Second)
	if provider != nil && provider.Before(expires) {
		expires = *provider
	}
	return &expires
}

func DurableMetadata(model string) []byte {
	encoded, _ := json.Marshal(map[string]string{"upstream_model": model})
	return encoded
}

func DurableError(err error) *fault.Error {
	if errors.Is(err, resources.ErrPayloadTooLarge) || errors.Is(err, resources.ErrMetadataTooLarge) {
		return fault.ServerError(http.StatusBadGateway, "upstream_response_too_large", "The provider resource exceeded the durable state bound.")
	}
	return fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The accepted provider resource could not be committed.")
}
