package pinned

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type BatchAccount struct {
	Route    *routing.Route
	Binding  *Binding
	Inputs   *signals.Inputs
	Envelope events.Envelope
	Fact     events.AttemptFact
}

func (x BatchAccount) SettlementTemplate(surface, lineOperation string) (*usage.Event, error) {
	now, inputs, p := x.Envelope.StartedAt, x.Inputs, x.Binding
	if inputs == nil || now.Sub(inputs.RefreshedAt()) > signals.PerformanceMaxAge {
		return nil, errors.New("batch pricing inputs are unavailable or stale")
	}
	fact := x.Fact
	fact.Status = http.StatusOK
	fact.Class = events.ClassSuccess
	fact.Committed = true
	fact.UsageObserved = false
	fact.UsageComplete = false
	fact.BillingUncertain = true
	if fact.Interaction != nil {
		interaction := *fact.Interaction
		interaction.UpstreamState = upstream.Accepted
		interaction.ClientState = usage.ClientUnobserved
		fact.Interaction = &interaction
	}
	fact.Price = inputs.Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, lineOperation, now)
	fact.Discount = inputs.Discount(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, now)
	fact.PricingPinned = true
	fact.CardPinned = true
	envelope := x.Envelope
	envelope.Operation, envelope.Surface, envelope.Attempts = lineOperation, surface, []events.AttemptFact{fact}
	event, err := events.UsageEvent(envelope)
	if err != nil {
		return nil, err
	}
	if event == nil {
		return nil, errors.New("batch usage event is unavailable")
	}
	if p.Provider.ProfileID == connectors.BedrockBatchProfile {
		uncertain := aggregateTariffNeedsPerRecordUsage(fact.Price) ||
			aggregateTariffNeedsPerRecordUsage(fact.CardRev.Explicit(string(p.Provider.Kind), p.Provider.VendorID, p.Model, lineOperation))
		policy, err := withPolicyFlag(*event.Attempts[0].Routing.Policy, "batch_aggregate_pricing_uncertain", uncertain)
		if err != nil {
			return nil, err
		}
		event.Attempts[0].Routing.Policy = &policy
	}
	if _, err := usage.Validate(event); err != nil {
		return nil, err
	}
	return event, nil
}

// A manifest supplies only aggregate text-token totals. Per-invocation fees,
// tiers and specialized meters cannot be reconstructed from those totals.
func aggregateTariffNeedsPerRecordUsage(price *rates.RoutingPrice) bool {
	if price == nil {
		return false
	}
	if len(price.Tiers) > 0 || len(price.ToolCalls) > 0 {
		return true
	}
	if price.PerRequest != nil && strings.Trim(*price.PerRequest, "0.") != "" {
		return true
	}
	for _, rate := range []*string{
		price.UnitPrice, price.CachedInputPerMillion,
		price.CacheWriteInputPerMillion, price.CacheWrite5MInputPerMillion, price.CacheWrite1HInputPerMillion,
		price.AudioInputPerMillion, price.CachedAudioInputPerMillion, price.AudioOutputPerMillion,
		price.ImageInputPerMillion, price.CachedImageInputPerMillion, price.ImageOutputPerMillion,
	} {
		if rate != nil {
			return true
		}
	}
	return false
}

func withPolicyFlag(policy json.RawMessage, name string, value bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(policy, &fields); err != nil {
		return nil, err
	}
	fields[name] = json.RawMessage(strconv.FormatBool(value))
	return json.Marshal(fields)
}
