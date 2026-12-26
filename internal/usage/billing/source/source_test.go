package source_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/usage/billing/source"
)

const pollingKey = "sk-admin-xxxxxxxxxxxxxxxxxxxxxxxx"

func lookup(t *testing.T, kind source.Kind) source.Source {
	t.Helper()
	s, ok := source.Lookup(kind)
	if !ok {
		t.Fatalf("no source %s", kind)
	}
	return s
}

func TestStoredCredentialsOpenOnlyForTheirFamily(t *testing.T) {
	googleStored := `{"source":"google_bigquery","credential":{"auth_mode":"adc"}}`
	for _, tc := range []struct {
		reader source.Kind
		stored string
		input  string
	}{
		{contract.BillingImportSourceOpenaiCosts, `{"source":"openai_costs","credential":"` + pollingKey + `"}`, `"` + pollingKey + `"`},
		{contract.BillingImportSourceAnthropicCostReport, `{"source":"openai_costs","credential":"` + pollingKey + `"}`, `"` + pollingKey + `"`},
		{contract.BillingImportSourceAwsCur, `{"source":"aws_cur","credential":{"auth_mode":"static","access_key_id":"BILLINGKEY1234567890","secret_access_key":"billing-secret-example"}}`, `{"auth_mode":"static","access_key_id":"BILLINGKEY1234567890","secret_access_key":"billing-secret-example"}`},
		{contract.BillingImportSourceAzureCostManagement, `{"source":"azure_cost_management","credential":{"auth_mode":"azure_client_secret","tenant_id":"tenant","client_id":"client","client_secret":"secret"}}`, `{"auth_mode":"azure_client_secret","tenant_id":"tenant","client_id":"client","client_secret":"secret"}`},
		{contract.BillingImportSourceGoogleBigquery, googleStored, `"{\"auth_mode\":\"adc\"}"`},
		{contract.BillingImportSourceOpenaiCosts, googleStored, ""},
		{contract.BillingImportSourceAzureCostManagement, `{"source":"aws_cur","credential":{"auth_mode":"workload"}}`, ""},
		{contract.BillingImportSourceOpenaiCosts, pollingKey, ""},
		{contract.BillingImportSourceOpenaiCosts, `{"source":"openai_costs","api_key":"` + pollingKey + `"}`, ""},
		{contract.BillingImportSourceAwsCur, `{"source":"aws_cur","auth_mode":"static","access_key_id":"BILLINGKEY1234567890","secret_access_key":"billing-secret-example"}`, ""},
		{contract.BillingImportSourceGoogleBigquery, `{"source":"google_bigquery","auth_mode":"adc"}`, ""},
	} {
		reader := lookup(t, tc.reader)
		opened, err := reader.Stored([]byte(tc.stored))
		if tc.input == "" {
			if err == nil {
				t.Errorf("%s opened %s", tc.reader, tc.stored)
			}
			continue
		}
		fresh, freshErr := reader.Credential(json.RawMessage(tc.input))
		sealed, sealErr := fresh.Seal()
		resealed, resealErr := reader.Stored(sealed)
		if err != nil || freshErr != nil || sealErr != nil || resealErr != nil || opened != fresh || resealed != fresh {
			t.Errorf("%s reading %q: %v %v %v %v, want the same credential as a fresh %s", tc.reader, tc.stored, err, freshErr, sealErr, resealErr, tc.input)
		}
	}
}

type pollingInputs struct {
	source.Inputs
	req source.Polling
}

func (p pollingInputs) Polling(context.Context) (source.Polling, error) { return p.req, nil }

// Replay a valid first page followed by the supplied final page. The worker
// replaces each emitted day's stored invoice, even when the day has no lines.
func pollCostPages(t *testing.T, kind source.Kind, lastPage []byte) ([]source.Period, error) {
	t.Helper()
	firstPage := costPage(t, kind, "1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "":
			_, _ = w.Write(firstPage)
		case "page-2-token":
			_, _ = w.Write(lastPage)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	src := lookup(t, kind)
	cred, err := src.Secret(pollingKey)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cred.Seal()
	if err != nil {
		t.Fatal(err)
	}
	imp, err := src.Open(nil, sealed)
	if err != nil {
		t.Fatal(err)
	}
	in := pollingInputs{req: source.Polling{
		Today:    time.Date(2025, 10, 4, 0, 0, 0, 0, time.UTC),
		Endpoint: server.URL,
		Client:   func(string) (*http.Client, error) { return server.Client(), nil },
	}}
	var periods []source.Period
	_, err = imp.Read(t.Context(), in, func(p source.Period) error {
		periods = append(periods, p)
		return nil
	})
	return periods, err
}

func costPage(t *testing.T, kind source.Kind, page string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + string(kind) + "_page" + page + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPollingRejectsInvalidDailyCoverage(t *testing.T) {
	t.Parallel()
	const openAI = contract.BillingImportSourceOpenaiCosts
	const anthropic = contract.BillingImportSourceAnthropicCostReport
	for _, tc := range []struct {
		name string
		kind source.Kind
		page string
	}{
		{"missing data", openAI, `{"has_more":false}`},
		{"missing start", openAI, `{"data":[{"results":[]}]}`},
		{"missing results", openAI, `{"data":[{"start_time":1759276800}]}`},
		{"open day", openAI, `{"data":[{"start_time":1759536000,"results":[]}]}`},
		{"short day", openAI, `{"data":[{"start_time":1759276800,"end_time":1759276900,"results":[]}]}`},
		{"null data", anthropic, `{"data":null}`},
		{"null results", anthropic, `{"data":[{"starting_at":"2025-10-03T00:00:00Z","results":null}]}`},
		{"outside window", anthropic, `{"data":[{"starting_at":"2025-09-03T00:00:00Z","results":[]}]}`},
		{"partial day", anthropic, `{"data":[{"starting_at":"2025-10-03T00:01:00Z","results":[]}]}`},
		{"wrong end", anthropic, `{"data":[{"starting_at":"2025-10-03T00:00:00Z","ending_at":"2025-10-05T00:00:00Z","results":[]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			periods, err := pollCostPages(t, tc.kind, []byte(tc.page))
			if source.CodeOf(err) != source.CodeResponse || len(periods) != 0 {
				t.Fatalf("emitted %d periods with error %v, want a response error before emission", len(periods), err)
			}
		})
	}
}

func TestPollingRetainsExplicitZeroDays(t *testing.T) {
	t.Parallel()
	for _, kind := range []source.Kind{contract.BillingImportSourceOpenaiCosts, contract.BillingImportSourceAnthropicCostReport} {
		t.Run(string(kind), func(t *testing.T) {
			periods, err := pollCostPages(t, kind, costPage(t, kind, "2"))
			if err != nil || len(periods) != 1 {
				t.Fatalf("got %d periods, error %v", len(periods), err)
			}
			days := periods[0].Days
			dates := days.Days()
			if len(dates) != 3 || len(days.Lines(dates[0])) == 0 || len(days.Lines(dates[1])) != 0 || len(days.Lines(dates[2])) == 0 {
				t.Fatalf("want two invoiced days separated by an explicit zero, got %v", days)
			}
		})
	}
}
