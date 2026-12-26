package source

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

var openAIProject = regexp.MustCompile(`^proj_[A-Za-z0-9]{1,64}$`)

type openAIScope struct {
	ProjectIDs []string `json:"project_ids,omitempty"`
}

func parseOpenAIScope(raw json.RawMessage) (openAIScope, error) {
	scope, err := parseIDScope[openAIScope](raw)
	if err != nil {
		return scope, err
	}
	return scope, validIDs("project_ids", scope.ProjectIDs, openAIProject, "project_ids must look like proj_ followed by 1 to 64 letters or digits")
}

type openAICostsPage struct {
	pagination
	Data []struct {
		StartTime *int64 `json:"start_time"`
		EndTime   *int64 `json:"end_time"`
		Results   []struct {
			Amount struct {
				Value    json.RawMessage `json:"value"`
				Currency string          `json:"currency"`
			} `json:"amount"`
			LineItem string `json:"line_item"`
		} `json:"results"`
	} `json:"data"`
}

func readOpenAICosts(ctx context.Context, client *http.Client, endpoint string, scope openAIScope, key apiKey, from, to time.Time) (Days, error) {
	base, err := endpointURL(endpoint, "/organization/costs")
	if err != nil {
		return Days{}, err
	}
	days := newDays()
	header := http.Header{"Authorization": {"Bearer " + string(key)}}
	query := func(page string) url.Values {
		values := url.Values{
			"start_time":    {strconv.FormatInt(from.Unix(), 10)},
			"end_time":      {strconv.FormatInt(to.Unix(), 10)},
			"bucket_width":  {"1d"},
			"limit":         {strconv.Itoa(pollingBucketLimit)},
			"group_by[]":    {"line_item"},
			"project_ids[]": scope.ProjectIDs,
		}
		if page != "" {
			values.Set("page", page)
		}
		return values
	}
	err = readPages(ctx, client, base, header, query, func(body []byte) (pagination, error) {
		var page openAICostsPage
		if err := decodeJSON(body, &page); err != nil {
			return pagination{}, err
		}
		if page.Data == nil {
			return pagination{}, fail(CodeResponse, errors.New("cost report has no data array"))
		}
		for _, bucket := range page.Data {
			if bucket.StartTime == nil || bucket.Results == nil {
				return pagination{}, fail(CodeResponse, errors.New("cost bucket requires start_time and results"))
			}
			day := time.Unix(*bucket.StartTime, 0).UTC()
			if !validPollingDay(day, from, to) || bucket.EndTime != nil && *bucket.EndTime != day.Add(24*time.Hour).Unix() {
				return pagination{}, fail(CodeResponse, errors.New("invalid cost bucket interval"))
			}
			days.include(day)
			for _, result := range bucket.Results {
				amount, err := decimalValue(result.Amount.Value)
				if err != nil {
					return pagination{}, fail(CodeResponse, err)
				}
				if err := days.add(day, result.LineItem, result.Amount.Currency, amount); err != nil {
					return pagination{}, err
				}
			}
		}
		return page.pagination, nil
	})
	return days, err
}
