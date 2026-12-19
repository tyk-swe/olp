package reconcile

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func TestReportWithholdsMixedCurrencyTotal(t *testing.T) {
	t.Parallel()
	provider := uuid.New()
	first := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	second := first.AddDate(0, 0, 1)
	usd := cellKey{ProviderID: provider, Day: first}
	eur := cellKey{ProviderID: provider, Day: second}
	report := build(inputs{
		window:   Range{Start: first, End: second.AddDate(0, 0, 1)},
		imports:  []providerImport{{ProviderID: provider}},
		coverage: []coveredDay{{cellKey: usd}, {cellKey: eur}},
		invoiced: []invoicedDay{
			{cellKey: usd, Amount: decimal.NewFromInt(5), Currencies: []string{"USD"}},
			{cellKey: eur, Amount: decimal.NewFromInt(7), Currencies: []string{"EUR"}},
		},
		currency: "USD",
	})
	if len(report.Items) != 2 || len(report.Totals) != 1 {
		t.Fatalf("report = %+v, want two days and one total", report)
	}
	if first, _ := report.Items[0].InvoicedCost.Get(); first != "5" {
		t.Errorf("USD day cost = %q, want 5", first)
	}
	if second, _ := report.Items[1].InvoicedCost.Get(); second != "7" {
		t.Errorf("EUR day cost = %q, want 7", second)
	}
	total := report.Totals[0]
	if why, _ := total.CaptureRateUnavailableReason.Get(); !total.InvoicedCost.IsNull() || why != "currency_mismatch" {
		t.Errorf("mixed currency total = %+v, want null cost and currency_mismatch", total)
	}
}
