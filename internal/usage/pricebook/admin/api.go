package admin

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/signing"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

type API struct {
	Access     *access.Server
	Normalizer pricebook.Normalizer

	Egress *egress.Policy

	Catalog     *catalog.Signed
	CatalogKeys signing.Keyring
}

func (s *API) Register(mux *http.ServeMux) {
	s.Access.Route(mux, "GET /api/v1/pricing/revisions", s.listPricingRevisions)
	s.Access.Route(mux, "POST /api/v1/pricing/revisions", s.createPricingRevision, access.MaxBody(1<<20))
	s.Access.Route(mux, "GET /api/v1/pricing/revisions/{pricing_revision_id}", s.getPricingRevision)
	s.Access.Route(mux, "GET /api/v1/reference-catalog", s.referenceCatalog)
	s.Access.Route(mux, "GET /api/v1/pricing/discounts", s.listPricingDiscounts)
	s.Access.Route(mux, "POST /api/v1/pricing/discounts", s.createPricingDiscount)
	s.Access.Route(mux, "POST /api/v1/pricing/quote", s.quotePricing)
	s.Access.Route(mux, "GET /api/v1/rate-cards", s.listRateCards)
	s.Access.Route(mux, "POST /api/v1/rate-cards", s.createRateCard)
	s.Access.Route(mux, "GET /api/v1/rate-cards/{rate_card_id}", s.getRateCard)
	s.Access.Route(mux, "GET /api/v1/rate-cards/{rate_card_id}/revisions", s.listRateCardRevisions)
	s.Access.Route(mux, "POST /api/v1/rate-cards/{rate_card_id}/revisions", s.createRateCardRevision, access.MaxBody(1<<20))
	s.Access.Route(mux, "GET /api/v1/rate-cards/{rate_card_id}/revisions/{rate_card_revision_id}", s.getRateCardRevision)
	s.Access.Route(mux, "GET /api/v1/pricing/sources", s.listPricingSources)
	s.Access.Route(mux, "POST /api/v1/pricing/sources", s.createPricingSource)
	s.Access.Route(mux, "GET /api/v1/pricing/sources/{pricing_source_id}", s.getPricingSource)
	s.Access.Route(mux, "PATCH /api/v1/pricing/sources/{pricing_source_id}", s.updatePricingSource)
	s.Access.Route(mux, "POST /api/v1/pricing/sources/{pricing_source_id}/refresh", s.refreshPricingSource)
	s.Access.Route(mux, "GET /api/v1/pricing/sources/{pricing_source_id}/snapshots", s.listPricingSourceSnapshots)
	s.Access.Route(mux, "POST /api/v1/pricing/source-snapshots/{pricing_source_snapshot_id}/publish",
		s.publishPricingSourceSnapshot, access.MaxBody(1<<20))
}
