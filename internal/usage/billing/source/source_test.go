package source_test

import (
	"encoding/json"
	"testing"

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
