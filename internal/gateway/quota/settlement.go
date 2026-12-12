package quota

import (
	"context"
	"log/slog"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

type CacheSettlement struct {
	Rate                *admission.Lease
	EmbeddingDispatched bool
	Cost, Charge        string
}

type Settlement struct {
	Key        *admission.Lease
	Dispatched bool
	Tokens     *int64
	Evidence   Evidence
	Cache      CacheSettlement
}

func (h *Holds) Settle(ctx context.Context, end Settlement, log *slog.Logger) {
	settled, refunded := h.takeCapLeases(end.Evidence)
	used := end.Dispatched || end.Evidence.CacheHit
	if rate := end.Cache.Rate; rate != nil {
		if used || end.Cache.EmbeddingDispatched {
			settled = append(settled, rate)
		} else {
			refunded = append(refunded, rate)
		}
	}
	var usage *admission.TokenUsage
	if end.Key != nil && used {
		end.recordCost()
		if end.Tokens != nil {
			usage = &admission.TokenUsage{Total: *end.Tokens}
		}
		settled = append(settled, end.Key)
	} else if end.Key != nil {
		refunded = append(refunded, end.Key)
	}
	if len(settled) > 0 {
		settleLeases(ctx, true, usage, log, settled...)
	}
	if len(refunded) > 0 {
		settleLeases(ctx, false, nil, log, refunded...)
	}
}

func (end Settlement) recordCost() {
	if !end.Key.HasCostReservation() {
		return
	}
	if end.Evidence.CacheHit {
		end.Key.SetActualCost(end.Cache.Cost, end.Cache.Charge)
		return
	}
	end.Key.SetActualCost(end.Evidence.Cost("").String(), end.Evidence.Charge().String())
}

func SettledTokens(facts []events.AttemptFact, estimate int64, countCache bool) *int64 {
	var total int64
	for index := range facts {
		fact := &facts[index]
		if fact.Cache != nil && !countCache {
			continue
		}
		actual := SettledAttemptTokens(fact, estimate)
		switch {
		case actual != nil:
			total = AddBounded(total, *actual)
		case fact.BillingUncertain || fact.UsageObserved:
			total = AddBounded(total, estimate)
		}
	}
	return &total
}
