package events

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/usage/rates"

	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

// Envelope is the single terminal, metadata-only record of one inference
// request. It never carries prompts, outputs, tool data, headers, or secrets.
type Envelope struct {
	SpanContext       trace.SpanContext
	CacheLookupReason usage.CacheLookupReason
	CacheResult       string
	ClientIP          string
	RequestID         string
	// AccountingID is the durable identity of this request. It is the request
	// id whenever the gateway minted it, and a fresh identifier when the
	// caller named its own: a client-supplied request id is echoed back for
	// correlation, but two callers may name the same one, and durable records
	// cannot be stored under a key their subject chooses.
	AccountingID string
	Actor        string
	// KeyID is the API key the request is accounted to; it is empty for the
	// gateway's keyless requests, whose Origin says why they were made.
	KeyID                string
	AgentPrincipalID     string
	MemberPrincipalID    string
	DelegationPairDigest string
	EndUserDigest        string
	// Origin is empty for a caller request. ParentRequestID is the accounting
	// identity of the caller request a shadow or classifier request serves.
	Origin          usage.Origin
	ParentRequestID string

	BudgetGroupID *string

	Attribution map[string]string

	EvaluatorGuardrailID string
	GuardrailDecisions   []guardrail.Evidence
	UserID               string
	Route                string
	RouteRevisionID      string
	ReleaseSequence      int64
	Family               string
	Mode                 string // unary or streaming
	Operation            string // shared operation
	Surface              string // client wire protocol
	Outcome              string // success, failure, or cancelled
	Status               int    // status sent to the client; 0 when nothing was sent
	// ErrorClass is the terminal failure code the client was given, such as
	// gateway_timeout or client_cancelled. It is empty on success.
	ErrorClass     string
	BudgetBoundary string
	Committed      bool
	StartedAt      time.Time
	// CompletedAt is when the request reached its terminal outcome.
	CompletedAt time.Time
	Duration    time.Duration
	// FirstByte is the time from the start of the request until the first
	// byte of the response payload reached the client. It is nil when no
	// payload was delivered, which includes every request answered with only
	// an error body.
	FirstByte *time.Duration
	// RuntimeGenerationID is the generation of the release this request was
	// pinned to; it is empty before the first release installs.
	RuntimeGenerationID string
	Usage               *wire.Usage // nil when the upstream reported no usage
	Attempts            []AttemptFact
	PayloadCaptured     bool
	PayloadOptedOut     bool
}

// AttemptFact records one credential attempt against one target.
type AttemptFact struct {
	Prompt             *usage.PromptReference
	Commitment         *routing.Commitment
	CommitmentPinned   bool
	Cache              *usage.CacheEvidence
	GuardrailDecisions []guardrail.Evidence
	BudgetExempt       bool
	CredentialSource   string
	Execution          *usage.ExecutionReference
	Interaction        *usage.InteractionEvidence
	// Leg is the fallback or selector route the attempt ran on; nil on the
	// route the caller named. Selector is the selector that chose its target,
	// Retry how many times the route's retry policy repeated it, and Budgets
	// the capped route, connection and slot its spend counts against.
	// Baseline is the most expensive target the selector avoided.
	Leg          *usage.RouteLeg
	Selector     string
	Baseline     *usage.Baseline
	Retry        int
	Budgets      []string
	FirstChunk   *time.Duration
	FirstOutput  *time.Duration
	Strategy     string
	PolicyDigest string
	VendorID     string
	Price        *rates.RoutingPrice
	// PricingPinned also records a submission-time decision when retained
	// resource routing does not produce a policy digest. Nil price is pinned.
	PricingPinned bool
	// Discount is the multiplier the plan pinned on the attempt.
	Discount *rates.RoutingDiscount
	// CardPinned records that accounting must use CardRev's ID exactly,
	// nil included; unpinned attempts resolve the card themselves.
	CardPinned bool
	// CardRev retains the terms resolved when this attempt started, even if
	// later routing inputs no longer contain that revision. Nil means no card.
	CardRev            *rates.RoutingCardRevision
	Ordinal            int
	TargetID           string
	ProviderID         string
	ProviderRequestID  string
	ProviderRevisionID string
	UpstreamModel      string
	SlotID             string
	CredentialID       string
	CredentialVersion  int
	Mode               string // unary or streaming
	Status             int    // upstream HTTP status; 0 when none was received
	Class              string // success or a failure class from the retry taxonomy
	Committed          bool
	StartedAt          time.Time
	Duration           time.Duration
	// FirstByte is the time from the start of the attempt until the upstream
	// response status was received. It is nil when no response arrived.
	FirstByte *time.Duration
	// RetryAfter is the delay the upstream asked for; nil unless it sent one.
	RetryAfter    *time.Duration
	Usage         *wire.Usage
	ResponseModel string
	FinishReasons []string
	// GenerationUsageDeferred delegates accounting to the durable background
	// resource, which retains this generation request until final usage arrives.
	GenerationUsageDeferred bool
	// UsageObserved reports that the upstream told this gateway what the
	// attempt consumed, UsageComplete that no further consumption can be
	// attributed to it, and BillingUncertain that the upstream may have
	// served and billed work this attempt cannot account for. Exactly one of
	// UsageComplete and BillingUncertain holds when usage was not observed.
	UsageObserved    bool
	UsageComplete    bool
	BillingUncertain bool
	// TokenlessUsage records a control call's absence of token consumption,
	// including file controls authorized through a generation route.
	TokenlessUsage   bool
	usageIncomplete  bool // native stream counters observed before terminal proof
	AdmissionRefused bool
	LocalRefusal     bool // valid native work could not be projected or persisted locally
	// EstimateProvenance says how the admission estimate of this attempt's
	// input was produced: usage.EstimateTokenizer, usage.EstimateCalibrated or
	// usage.EstimateHeuristic. It is empty when no estimate was made, as for a
	// stored-response call, a realtime session or a job poll, and
	// EstimatedInputTokens, the input alone without the allowed output, is
	// recorded only when it is not. ModelFamily is the tokenizer family of the
	// attempt's model, recorded whether or not an estimate was.
	EstimatedInputTokens int64
	EstimateProvenance   string
	ModelFamily          string
}

// ObserveUsage retains counters without promoting intermediate stream evidence
// to proof that no further work was billed.
func (a *AttemptFact) ObserveUsage(observed *wire.Usage, complete bool) {
	a.Usage = observed
	a.usageIncomplete = observed != nil && !complete
	a.TokenlessUsage = false
}

// RecordEvidence records what the attempt proves about upstream billing. The
// caller's fallback matters when counters are absent; native partial counters
// retain their explicit uncertainty even when the transport has ended.
func (a *AttemptFact) RecordEvidence(uncertain bool) {
	switch {
	case a.Usage != nil:
		a.UsageObserved, a.UsageComplete, a.BillingUncertain = true, !a.usageIncomplete, a.usageIncomplete
	case a.GenerationUsageDeferred || uncertain:
		a.UsageObserved, a.UsageComplete, a.BillingUncertain = false, false, true
	default:
		a.UsageObserved, a.UsageComplete, a.BillingUncertain = false, true, false
	}
}

const (
	ClassSuccess  = "success"
	ClassCacheHit = "cache_hit"
)

// Sink receives every terminal envelope exactly once.
type Sink interface {
	Terminal(Envelope)
}

// LogSink writes envelopes as structured metadata-only log records.
type LogSink struct{ Log *slog.Logger }

type logAttempt struct {
	Ordinal            int                        `json:"ordinal"`
	Prompt             *usage.PromptReference     `json:"prompt"`
	ProviderID         string                     `json:"provider_id"`
	ProviderRevisionID string                     `json:"provider_revision_id"`
	UpstreamModel      string                     `json:"upstream_model"`
	CredentialSource   string                     `json:"credential_source"`
	CredentialID       string                     `json:"credential_id"`
	StartedAt          time.Time                  `json:"started_at"`
	Usage              *wire.Usage                `json:"usage"`
	TargetID           string                     `json:"target_id"`
	SlotID             string                     `json:"slot_id"`
	CredentialVersion  int                        `json:"credential_version"`
	Status             int                        `json:"status"`
	Class              string                     `json:"class"`
	Committed          bool                       `json:"committed"`
	Duration           time.Duration              `json:"duration"`
	Mode               string                     `json:"mode"`
	FirstByte          *time.Duration             `json:"first_byte"`
	RetryAfter         *time.Duration             `json:"retry_after"`
	UsageObserved      bool                       `json:"usage_observed"`
	UsageComplete      bool                       `json:"usage_complete"`
	BillingUncertain   bool                       `json:"billing_uncertain"`
	Interaction        *usage.InteractionEvidence `json:"interaction"`
}

func (l LogSink) Terminal(e Envelope) {
	if l.Log == nil || !l.Log.Enabled(context.Background(), slog.LevelInfo) {
		return
	}
	attempts := make([]logAttempt, len(e.Attempts))
	for i, a := range e.Attempts {
		attempts[i] = logAttempt{
			Ordinal:            a.Ordinal,
			Prompt:             a.Prompt,
			ProviderID:         a.ProviderID,
			ProviderRevisionID: a.ProviderRevisionID,
			UpstreamModel:      a.UpstreamModel,
			CredentialSource:   a.CredentialSource,
			CredentialID:       a.CredentialID,
			StartedAt:          a.StartedAt,
			Usage:              a.Usage,
			TargetID:           a.TargetID,
			SlotID:             a.SlotID,
			CredentialVersion:  a.CredentialVersion,
			Status:             a.Status,
			Class:              a.Class,
			Committed:          a.Committed,
			Duration:           a.Duration,
			Mode:               a.Mode,
			FirstByte:          a.FirstByte,
			RetryAfter:         a.RetryAfter,
			UsageObserved:      a.UsageObserved,
			UsageComplete:      a.UsageComplete,
			BillingUncertain:   a.BillingUncertain,
			Interaction:        a.Interaction,
		}
	}
	args := []any{
		slog.String("request_id", e.RequestID),
		slog.String("accounting_id", e.AccountingID),
		slog.String("client_ip", e.ClientIP),
		slog.String("route_revision_id", e.RouteRevisionID),
		slog.Time("started_at", e.StartedAt),
		slog.Any("usage", e.Usage),
		slog.String("actor", e.Actor),
		slog.String("key_id", e.KeyID),
		slog.String("user_id", e.UserID),
		slog.String("route", e.Route),
		slog.Int64("release_sequence", e.ReleaseSequence),
		slog.String("family", e.Family),
		slog.String("mode", e.Mode),
		slog.String("operation", e.Operation),
		slog.String("surface", e.Surface),
		slog.String("runtime_generation_id", e.RuntimeGenerationID),
		slog.String("outcome", e.Outcome),
		slog.Int("status", e.Status),
		slog.String("error_class", e.ErrorClass),
		slog.String("budget_boundary", e.BudgetBoundary),
		slog.Bool("committed", e.Committed),
		slog.Time("completed_at", e.CompletedAt),
		slog.Duration("duration", e.Duration),
		slog.Any("first_byte", e.FirstByte),
		slog.Int("attempt_count", len(e.Attempts)),
		slog.Any("attempts", attempts),
		slog.Bool("usage_known", e.Usage != nil),
	}
	if e.Usage != nil {
		args = append(args, slog.Int64("input_tokens", e.Usage.InputTokens), slog.Int64("output_tokens", e.Usage.OutputTokens))
	}
	ctx := context.Background()
	if e.SpanContext.IsValid() {
		l.Log.InfoContext(trace.ContextWithSpanContext(ctx, e.SpanContext), "inference request", args...)
		return
	}
	l.Log.InfoContext(ctx, "inference request", args...)
}
