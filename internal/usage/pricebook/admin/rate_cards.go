package admin

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type rateCardInput struct {
	Owner struct {
		Kind string  `json:"kind"`
		ID   *string `json:"id"`
	} `json:"owner"`
}

type cardRevisionInput struct {
	EffectiveAt *time.Time    `json:"effective_at"`
	Markup      *string       `json:"markup"`
	Prices      []rates.Price `json:"prices"`
}

const cardColumns = `SELECT c.id::text, c.organization_id::text, o.name, c.project_id::text, p.name, c.created_at
    FROM olp.rate_cards c
    LEFT JOIN olp.organizations o ON o.id = c.organization_id
    LEFT JOIN olp.projects p ON p.id = c.project_id`

func scanCard(row interface{ Scan(...any) error }) (pricebook.RateCard, error) {
	var c pricebook.RateCard
	var organizationID, organization, projectID, project *string
	err := row.Scan(&c.ID, &organizationID, &organization, &projectID, &project, &c.CreatedAt)
	c.Owner.Kind = "installation"
	switch {
	case projectID != nil:
		c.Owner.Kind = "project"
		c.Owner.ProjectID, c.Owner.Project = projectID, project
	case organizationID != nil:
		c.Owner.Kind = "organization"
		c.Owner.OrganizationID, c.Owner.Organization = organizationID, organization
	}
	return c, err
}

func loadCardRevisionSummaries(ctx context.Context, q database.Queryer, cardID string) ([]pricebook.CardRevisionSummary, error) {
	summaries, err := loadCardRevisionSummariesByCards(ctx, q, []string{cardID})
	if err != nil {
		return nil, err
	}
	if revisions := summaries[cardID]; revisions != nil {
		return revisions, nil
	}
	return []pricebook.CardRevisionSummary{}, nil
}

func loadCardRevisionSummariesByCards(ctx context.Context, q database.Queryer, cardIDs []string) (map[string][]pricebook.CardRevisionSummary, error) {
	if len(cardIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, pricebook.CardRevisionSummaryColumns+
		` WHERE r.rate_card_id = ANY($1::uuid[])
		  AND (r.revision=(SELECT MAX(revision) FROM olp.rate_card_revisions WHERE rate_card_id=r.rate_card_id)
		   OR r.id=(SELECT id FROM olp.rate_card_revisions
		            WHERE rate_card_id=r.rate_card_id AND effective_at <= now()
		            ORDER BY effective_at DESC, revision DESC LIMIT 1))
		  ORDER BY r.rate_card_id, r.revision DESC`, cardIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byCard := make(map[string][]pricebook.CardRevisionSummary, len(cardIDs))
	for rows.Next() {
		revision, err := pricebook.ScanCardRevisionSummary(rows)
		if err != nil {
			return nil, err
		}
		byCard[revision.RateCardID] = append(byCard[revision.RateCardID], revision)
	}
	return byCard, rows.Err()
}
