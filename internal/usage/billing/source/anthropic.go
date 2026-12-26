package source

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
)

var anthropicWorkspace = regexp.MustCompile(`^(?:wrkspc_[A-Za-z0-9]{1,64}|default)$`)

type anthropicScope struct {
	WorkspaceIDs []string `json:"workspace_ids,omitempty"`
}

func parseAnthropicScope(raw json.RawMessage) (anthropicScope, error) {
	scope, err := parseIDScope[anthropicScope](raw)
	if err != nil {
		return scope, err
	}
	return scope, validIDs("workspace_ids", scope.WorkspaceIDs, anthropicWorkspace, "workspace_ids must look like wrkspc_ followed by 1 to 64 letters or digits, or be default")
}

type anthropicCostPage struct {
	pagination
	Data []struct {
		StartingAt time.Time  `json:"starting_at"`
		EndingAt   *time.Time `json:"ending_at"`
		Results    []struct {
			Amount      json.RawMessage `json:"amount"`
			Currency    string          `json:"currency"`
			CostType    string          `json:"cost_type"`
			Description string          `json:"description"`
			WorkspaceID string          `json:"workspace_id"`
		} `json:"results"`
	} `json:"data"`
}

func readAnthropicCosts(ctx context.Context, client *http.Client, endpoint string, scope anthropicScope, key apiKey, from, to time.Time) (Days, error) {
	base, err := endpointURL(endpoint, "/v1/organizations/cost_report")
	if err != nil {
		return Days{}, err
	}
	days := newDays()
	header := http.Header{"X-Api-Key": {string(key)}, "Anthropic-Version": {"2023-06-01"}}
	query := func(page string) url.Values {
		values := url.Values{
			"starting_at":  {from.Format(time.RFC3339)},
			"ending_at":    {to.Format(time.RFC3339)},
			"bucket_width": {"1d"},
			"group_by[]":   {"description", "workspace_id"},
			"limit":        {strconv.Itoa(pollingBucketLimit)},
		}
		if page != "" {
			values.Set("page", page)
		}
		return values
	}
	err = readPages(ctx, client, base, header, query, func(body []byte) (pagination, error) {
		var page anthropicCostPage
		if err := decodeJSON(body, &page); err != nil {
			return pagination{}, err
		}
		if page.Data == nil {
			return pagination{}, fail(CodeResponse, errors.New("cost report has no data array"))
		}
		for _, bucket := range page.Data {
			if bucket.StartingAt.IsZero() || bucket.Results == nil {
				return pagination{}, fail(CodeResponse, errors.New("cost bucket requires starting_at and results"))
			}
			day := bucket.StartingAt.UTC()
			if !validPollingDay(day, from, to) || bucket.EndingAt != nil && !bucket.EndingAt.Equal(day.Add(24*time.Hour)) {
				return pagination{}, fail(CodeResponse, errors.New("invalid cost bucket interval"))
			}
			days.include(day)
			for _, result := range bucket.Results {
				if len(scope.WorkspaceIDs) > 0 && !slices.Contains(scope.WorkspaceIDs, cmp.Or(result.WorkspaceID, "default")) {
					continue
				}
				cents, err := decimalValue(result.Amount)
				if err != nil {
					return pagination{}, fail(CodeResponse, err)
				}
				if err := days.add(day, cmp.Or(result.Description, result.CostType), result.Currency, cents.Shift(-2)); err != nil {
					return pagination{}, err
				}
			}
		}
		return page.pagination, nil
	})
	return days, err
}
