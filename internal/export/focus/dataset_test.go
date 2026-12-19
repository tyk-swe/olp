package focus

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"slices"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/tyk-swe/olp/internal/export/destination"
)

var chargeDay = time.Date(2026, time.March, 14, 0, 0, 0, 0, time.UTC)

func datasetFor(b destination.CostBasis) dataset {
	return dataset{sinkID: "sink", sinkName: "finance", installationID: "installation", installationName: "Example", currency: "USD", day: chargeDay, basis: bases[b]}
}

func usageFor(cost string, committed bool) usageRow {
	amount := decimal.RequireFromString(cost)
	return usageRow{
		consumer: "project", consumerName: "Project", providerID: "provider", connectionName: "Primary",
		vendorID: "openai", providerKind: "openai", model: "gpt", operation: "chat", route: "default",
		apiKeyID: "key", attribution: "{}", committed: committed, commitmentPeriod: "month",
		allocated: decimal.NewNullDecimal(amount.Div(decimal.NewFromInt(4))), component: "input_tokens",
		unit: "1000000 Tokens", listUnitPrice: decimal.NewFromInt(2), contractedUnitPrice: decimal.NewFromInt(1),
		quantity: decimal.NewFromInt(1), listCost: amount.Mul(decimal.NewFromInt(2)), contractedCost: amount, attempts: 1,
	}
}

func readPart(t *testing.T, body []byte) [][]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(gz).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestChargeBasisNeverAppliesCommitments(t *testing.T) {
	row := usageFor("0.5", true)
	for basis, applied := range map[destination.CostBasis]bool{destination.Cost: true, destination.Charge: false} {
		t.Run(string(basis), func(t *testing.T) {
			got, err := assemble(datasetFor(basis), 1, chargeDay.Add(30*time.Hour), "test", []usageRow{row}, nil, facts{})
			if err != nil {
				t.Fatal(err)
			}
			records := readPart(t, got.objects[0].Body)
			cell := func(column string) string { return records[1][slices.Index(records[0], column)] }
			if (cell("CommitmentDiscountId") != "") != applied || (cell("CommitmentDiscountStatus") != "") != applied {
				t.Errorf("commitment columns id=%q status=%q, want applied=%v", cell("CommitmentDiscountId"), cell("CommitmentDiscountStatus"), applied)
			}
			want := cell("ContractedCost")
			if applied {
				want = row.allocated.Decimal.String()
			}
			if !decimal.RequireFromString(cell("EffectiveCost")).Equal(decimal.RequireFromString(want)) {
				t.Errorf("EffectiveCost = %s, want %s", cell("EffectiveCost"), want)
			}
		})
	}
}
