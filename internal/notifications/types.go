package notifications

type Event string

const (
	EventBudgetExhausted           Event = "budget.exhausted"
	EventBudgetThreshold           Event = "budget.threshold"
	EventKeyExpiring               Event = "key.expiring"
	EventKeyRotated                Event = "key.rotated"
	EventModelRetirement           Event = "model.retirement"
	EventProviderCircuitClosed     Event = "provider.circuit.closed"
	EventProviderCircuitOpen       Event = "provider.circuit.open"
	EventProviderCredentialFailing Event = "provider.credential.failing"
	EventProviderErrorRate         Event = "provider.error_rate"
	EventProviderGrantLapsed       Event = "provider.grant.lapsed"
	EventReportSpend               Event = "report.spend"
	EventRouteLatency              Event = "route.latency"
	EventRuntimeInstallFailed      Event = "runtime.install_failed"
	EventSpendSpike                Event = "spend.spike"
	EventWorkerStale               Event = "worker.stale"
)

type DestinationType string

const (
	DestinationTypeDiscord   DestinationType = "discord"
	DestinationTypeEmail     DestinationType = "email"
	DestinationTypeMsteams   DestinationType = "msteams"
	DestinationTypePagerduty DestinationType = "pagerduty"
	DestinationTypeSlack     DestinationType = "slack"
	DestinationTypeWebhook   DestinationType = "webhook"
)

type deliveryStatus string

const (
	deliveryStatusDelivered deliveryStatus = "delivered"
	deliveryStatusFailed    deliveryStatus = "failed"
)
