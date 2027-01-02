package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/param"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func (s *API) listPricingDiscounts(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.Access.Pool.Query(r.Context(),
		pricebook.DiscountColumns+" WHERE d.id<$1::uuid ORDER BY d.id DESC LIMIT $2",
		page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items := []pricebook.Discount{}
	for rows.Next() {
		d, err := pricebook.ScanDiscount(rows)
		if err != nil {
			return httpkit.Reply{}, err
		}
		items = append(items, d)
	}
	if err = rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(d pricebook.Discount) string { return d.ID }), nil
}

func (s *API) createPricingDiscount(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input pricebook.DiscountInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(s.Access, r, access.Create("pricing_discounts", nil, input.ProviderKind+":"+ptr.Value(input.VendorID)+":"+ptr.Value(input.ProviderID)), input, access.Unlocked, func(tx pgx.Tx, principal authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		discount, err := pricebook.NormalizeDiscount(r.Context(), tx, input, s.Normalizer)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		discount, err = pricebook.CreateDiscount(r.Context(), tx, principal.UserID(), discount)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: http.StatusCreated,
			Location: "/api/v1/pricing/discounts/" + discount.ID, Body: discount}
		return result, access.Event{Action: "pricing_discount.create", Resource: "pricing_discount", ID: discount.ID}, nil
	})
}

// parseBoolQuery parses an optional boolean query parameter, defaulting false.
func parseBoolQuery(r *http.Request, name string) (bool, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return false, nil
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return false, problem.Fail(http.StatusBadRequest, "invalid_query", name+" must be true or false.")
	}
	return parsed, nil
}

type revisionListQuery struct {
	limit         int
	before        *int
	includePrices bool
}

func parseRevisionListQuery(r *http.Request) (revisionListQuery, error) {
	query := r.URL.Query()
	limit, err := param.Limit(query)
	if err != nil {
		return revisionListQuery{}, err
	}
	before, err := param.RevisionCursor(query)
	if err != nil {
		return revisionListQuery{}, err
	}
	includePrices, err := parseBoolQuery(r, "include_prices")
	if err != nil {
		return revisionListQuery{}, err
	}
	return revisionListQuery{limit: limit, before: before, includePrices: includePrices}, nil
}

func (s *API) listPricingRevisions(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	q, err := parseRevisionListQuery(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if q.includePrices {
		items, next, err := pricebook.ListRevisions(r.Context(), s.Access.Pool, q.before, q.limit)
		if err != nil {
			return httpkit.Reply{}, err
		}
		return httpkit.OK(param.Page[pricebook.Revision]{Items: items, NextCursor: next}), nil
	}
	items, next, err := pricebook.ListRevisionSummaries(r.Context(), s.Access.Pool, q.before, q.limit)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(param.Page[pricebook.RevisionSummary]{Items: items, NextCursor: next}), nil
}

func (s *API) getPricingRevision(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "pricing_revision_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	revision, err := pricebook.GetRevision(r.Context(), s.Access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(revision), nil
}

// pricingRevisionInput is the documented creation payload. effective_at is a
// pointer so an omitted field is refused instead of defaulting to the zero
// time, which would silently backdate every rate.
type pricingRevisionInput struct {
	EffectiveAt *time.Time    `json:"effective_at"`
	Prices      []rates.Price `json:"prices"`
}

func (s *API) createPricingRevision(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input pricingRevisionInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.EffectiveAt == nil {
		return httpkit.Reply{}, problem.Invalid("effective_at",
			"Give the time these prices take effect.")
	}
	return access.Mutate(s.Access, r, access.Change("pricing_revisions", ""), input, access.Unlocked, func(tx pgx.Tx, principal authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		revision, err := pricebook.CreateRevision(r.Context(), tx, principal.UserID(), *input.EffectiveAt,
			input.Prices, s.Normalizer)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: 201, Body: revision}
		return result, access.Event{Action: "pricing_revision.create", Resource: "pricing_revision", ID: revision.ID}, nil
	})
}

func (s *API) referenceCatalog(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	if s.Catalog == nil {
		return httpkit.Reply{}, problem.Fail(503, "reference_catalog_unavailable", "This process holds no verified reference catalog.")
	}
	return httpkit.OK(s.Catalog.Summary()), nil
}

// quotePricing runs the same pricing SQL accounting runs — unpinned, at the
// simulated instant, with the given project as the charge's consumer — in a
// transaction it never commits, so quoting writes and audits nothing.
func (s *API) quotePricing(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input quoteInput
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	providerID, err := ids.Parse(input.ProviderID)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid("provider_id", "Use a valid provider identifier.")
	}
	if input.Model == "" || len(input.Model) > 200 {
		return httpkit.Reply{}, problem.Invalid("model", "Name the model to quote.")
	}
	if !usage.ValidOperation(input.Operation) {
		return httpkit.Reply{}, problem.Invalid("operation", "Use an operation name.")
	}
	var quantities usage.AttemptUsage
	if string(input.Usage) == "null" || json.Unmarshal(input.Usage, &quantities) != nil {
		return httpkit.Reply{}, problem.Invalid("usage", "Use an attempt usage object.")
	}
	quantities.Evidence = usage.EvidenceObservedComplete
	if _, err := usage.ValidateUsage(&quantities, 1); err != nil {
		return httpkit.Reply{}, problem.Invalid("usage", err.Error())
	}
	startedAt := time.Now().UTC()
	if input.StartedAt != nil {
		startedAt = input.StartedAt.UTC()
		if startedAt.After(time.Now()) {
			return httpkit.Reply{}, problem.Invalid("started_at", "Use a past or present time.")
		}
	}
	successful := true
	if input.Successful != nil {
		successful = *input.Successful
	}
	var project string
	if input.ProjectID != nil {
		project, err = ids.Parse(*input.ProjectID)
		if err != nil {
			return httpkit.Reply{}, problem.Invalid("project_id", "Use a valid project identifier.")
		}
	}
	tx, err := s.Access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(r.Context())) }()
	event := &usage.Event{Operation: input.Operation, ObservedAt: startedAt}
	pricing, err := pricebook.Quote(r.Context(), tx, pricebook.QuoteInput{
		Event:      event,
		Usage:      quantities,
		StartedAt:  startedAt,
		Successful: successful,
		ProviderID: providerID,
		Model:      input.Model,
		Project:    project,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return httpkit.Reply{}, problem.Invalid("provider_id", "Name an existing provider.")
	}
	if err != nil {
		return httpkit.Reply{}, err
	}
	if project != "" {
		var exists bool
		if err = tx.QueryRow(r.Context(),
			"SELECT EXISTS(SELECT 1 FROM olp.projects WHERE id=$1::uuid)", project).Scan(&exists); err != nil {
			return httpkit.Reply{}, err
		}
		if !exists {
			return httpkit.Reply{}, problem.Invalid("project_id", "Name an existing project.")
		}
	}
	var commitment any
	if pricing.CommitmentAmount != nil {
		commitment = map[string]any{"amount": *pricing.CommitmentAmount, "period": *pricing.CommitmentPeriod}
	}
	components := pricing.Components
	if components == nil {
		components = []string{}
	}
	reply := map[string]any{
		"currency":              pricing.Currency,
		"pricing_revision_id":   pricing.PricingRevisionID,
		"discount_id":           pricing.DiscountID,
		"rate_card_revision_id": pricing.RateCardRevisionID,
		"complete":              pricing.Complete,
		"list_cost":             pricing.ListCost,
		"cost":                  pricing.EstimatedCost,
		"charge":                pricing.Charge,
		"components":            components,
		"commitment":            commitment,
	}
	return httpkit.Reply{Status: http.StatusOK, Body: reply}, nil
}

type quoteInput struct {
	ProviderID string          `json:"provider_id"`
	Model      string          `json:"model"`
	Operation  string          `json:"operation"`
	Usage      json.RawMessage `json:"usage"`
	StartedAt  *time.Time      `json:"started_at"`
	Successful *bool           `json:"successful"`
	ProjectID  *string         `json:"project_id"`
}
