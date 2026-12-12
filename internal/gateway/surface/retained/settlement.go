package retained

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func (s surface) prepareAccounting(x *kernel.Run, p *kernel.Pin, route *routing.Route, r *resources.Resource, e retained.Endpoint) *fault.Error {
	if !e.Metered {
		return nil
	}
	models := []string{p.Model}
	var metadata struct {
		AuthorizedModels []string `json:"authorized_models"`
	}
	_ = json.Unmarshal(r.Metadata, &metadata)
	if metadata.AuthorizedModels != nil {
		models = metadata.AuthorizedModels
	}
	templates := map[string]*usage.Event{}
	for _, model := range models {
		cp := p.WithModel(model)
		operation := e.Operation
		if operation == "eval" {
			operation = "generation"
		}
		price := x.Pricing.RoutingInputs().Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, model, operation, s.kernel.Entry.Now())
		if price == nil || !priceCovers(price, e.Operation, r.Metadata) {
			return fault.ServerError(503, "pricing_unavailable", "Every retained billing component and model needs a published price before acceptance.")
		}
		if e.Operation == "eval" && !evalPricingSupported(price, x.AttemptCardRevisionForRoute(p.Provider.ID, route, x.Identity.StartedAt()), string(p.Provider.Kind), p.Provider.VendorID, model) {
			return fault.PolicyUnavailable("unsupported_metered_operation", "Evaluation totals cannot establish per-invocation input tiers; publish prices and rate cards without those tiers.")
		}
		template, err := s.kernel.Retained.BatchAccount(x, cp).SettlementTemplate(e.Surface, operation)
		if err != nil {
			return fault.ServerError(503, "pricing_unavailable", "Retained accounting could not be pinned.")
		}
		template.Origin = usage.OriginRetainedSettlement
		template.Attempts[0].Routing.Budgets = append(template.Attempts[0].Routing.Budgets, p.Provider.ID, p.Slot.ID, route.ID)
		templates[model] = template
	}
	r.RetainedAccounting = &resources.RetainedAccounting{Operation: e.Operation, Templates: templates, TokenConsuming: e.Operation == "fine_tuning" || (e.Operation == "eval" && len(models) > 0)}
	return nil
}

func evalPricingSupported(price *rates.RoutingPrice, card *rates.RoutingCardRevision, kind, vendor, model string) bool {
	if price != nil && len(price.Tiers) > 0 {
		return false
	}
	explicit := card.Explicit(kind, vendor, model, "generation")
	return explicit == nil || len(explicit.Tiers) == 0
}

func priceCovers(price *rates.RoutingPrice, operation string, metadata []byte) bool {
	switch operation {
	case "fine_tuning":
		return price.TrainingPerMillion != nil
	case "vector_store":
		return price.StoragePerGiBDay != nil
	case "context_cache":
		return price.CacheStoragePerMillionTokenHour != nil
	case "eval":
		return price.InputPerMillion != nil && price.OutputPerMillion != nil
	case "container":
		var meta struct {
			Tier string `json:"memory_tier"`
		}
		_ = json.Unmarshal(metadata, &meta)
		if meta.Tier == "" {
			return false
		}
		_, ok := price.ContainerPerSession[meta.Tier]
		return ok
	}
	return false
}
