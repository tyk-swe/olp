package respcache

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
)

func (s *Service) embedding(ctx context.Context, x *Request, slug, text string) ([]float32, string, error) {
	route, ok := x.Snapshot.FindRoute(slug)
	if !ok || !x.Authority.Allows("inference", route.Slug, route.ProjectID, x.Now()) {
		return nil, "", errors.New("embedding route unavailable")
	}
	authority := quota.FilterAuthorityLimits(x.Authority, quota.LimitFilter{Tokens: true, Budgets: true})
	// The parent owns the shared caller concurrency slot. The distinct
	// embeddings route still enforces its own per-route request/concurrency caps.
	authority.Policy.RouteLimits = x.Authority.Policy.RouteLimits
	body, _ := json.Marshal(map[string]any{"model": route.Slug, "input": text, "encoding_format": "float"})
	raw, fact, err := x.Embed(ctx, &route, authority, body)
	if err != nil {
		return nil, "", err
	}
	var response struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &response) != nil || len(response.Data) != 1 {
		return nil, "", errors.New("invalid embedding response")
	}
	vector := response.Data[0].Embedding
	if err := cache.ValidateVector(vector); err != nil {
		return nil, "", err
	}
	if fact.Class != events.ClassSuccess {
		return nil, "", errors.New("missing embedding provenance")
	}
	// The successful attempt may be a weighted or failover target. Pin the
	// vector space to that model and provider revision, not just the route.
	identity, _ := json.Marshal([]string{fact.ProviderID, fact.ProviderRevisionID, fact.UpstreamModel})
	return vector, hexDigest(identity), nil
}
