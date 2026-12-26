package source

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const (
	pollingBucketLimit = 31
	maxPages           = 20
)

type apiKey string

func parseAPIKey(key string) (apiKey, error) {
	if n := len(key); n < 20 || n > 512 {
		return "", problem.Invalid("credential", "credential must be 20 to 512 bytes")
	}
	for _, r := range key {
		if r < 0x21 || r > 0x7e {
			return "", problem.Invalid("credential", "credential must be printable ASCII without whitespace")
		}
	}
	return apiKey(key), nil
}

func parseIDScope[S any](raw json.RawMessage) (S, error) {
	var scope S
	if len(raw) == 0 || string(raw) == "null" {
		return scope, nil
	}
	if err := oif.DecodeStrict(raw, &scope); errors.Is(err, oif.ErrTrailingData) {
		return scope, problem.Invalid("scope", "scope must be a single JSON document")
	} else if err != nil {
		return scope, problem.Invalid("scope", "scope must be a JSON object with only the source's keys")
	}
	return scope, nil
}

func validIDs(field string, ids []string, pattern *regexp.Regexp, message string) error {
	if len(ids) > 100 {
		return problem.Invalid("scope."+field, "at most 100 "+field)
	}
	if slices.ContainsFunc(ids, func(id string) bool { return !pattern.MatchString(id) }) {
		return problem.Invalid("scope."+field, message)
	}
	return nil
}

func window(req Polling) (time.Time, time.Time) {
	if req.ImportedThrough == nil {
		return req.Today.AddDate(0, 0, -30), req.Today
	}
	return minTime(*req.ImportedThrough, req.Today.AddDate(0, 0, -7)), req.Today
}

// A bucket replaces the entire stored invoice for its UTC day. Never let a
// partial or out-of-window bucket overwrite a previously imported day.
func validPollingDay(start, from, to time.Time) bool {
	return !start.Before(from) && start.Before(to) && start.Equal(day(start))
}

type costReport func(ctx context.Context, client *http.Client, endpoint string, from, to time.Time) (Days, error)

func readPolling(ctx context.Context, req Polling, emit func(Period) error, report costReport) (*Resume, error) {
	client, err := req.Client(req.Endpoint)
	if err != nil {
		return nil, fail(CodeEndpoint, err)
	}
	start, end := window(req)
	for from := start; from.Before(end); from = from.AddDate(0, 0, pollingBucketLimit) {
		days, err := report(ctx, client, req.Endpoint, from, minTime(from.AddDate(0, 0, pollingBucketLimit), end))
		if err != nil {
			return nil, err
		}
		if err := emit(Period{Days: days}); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

type pagination struct {
	HasMore  bool   `json:"has_more"`
	NextPage string `json:"next_page"`
}

func readPages(ctx context.Context, client *http.Client, base string, header http.Header, query func(page string) url.Values, handle func(body []byte) (pagination, error)) error {
	page := ""
	for count := 0; ; count++ {
		if count == maxPages {
			return fail(CodeResponse, errors.New("cost report exceeded 20 pages"))
		}
		body, err := getBody(ctx, client, base+"?"+query(page).Encode(), header)
		if err != nil {
			return err
		}
		next, err := handle(body)
		if err != nil {
			return err
		}
		if !next.HasMore {
			return nil
		}
		if next.NextPage == "" {
			return fail(CodeResponse, errors.New("cost report has no continuation cursor"))
		}
		page = next.NextPage
	}
}

func getBody(ctx context.Context, client *http.Client, endpoint string, header http.Header) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fail(CodeEndpoint, err)
	}
	req.Header = header.Clone()
	resp, err := client.Do(req)
	if err != nil {
		return nil, transportFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, statusFailure(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, transportFailure(ctx, err)
	}
	if len(body) > maxBodyBytes {
		return nil, fail(CodeResponse, errors.New("response exceeds the 4 MiB cap"))
	}
	return body, nil
}

func decodeJSON(body []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return fail(CodeResponse, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fail(CodeResponse, oif.ErrTrailingData)
	}
	return nil
}

func decimalValue(raw json.RawMessage) (decimal.Decimal, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return decimal.Decimal{}, errors.New("amount is missing")
	}
	var quoted string
	if json.Unmarshal(raw, &quoted) == nil {
		return decimal.NewFromString(quoted)
	}
	return decimal.NewFromString(text)
}

func endpointURL(endpoint, path string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fail(CodeEndpoint, err)
	}
	base := strings.TrimRight(u.Path, "/")
	joined := base + path
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(path, "/v1/") {
		joined = base + strings.TrimPrefix(path, "/v1")
	}
	return (&url.URL{Scheme: u.Scheme, User: u.User, Host: u.Host, Path: joined}).String(), nil
}
