package usage

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
)

const WireVersion = 1

var ErrUnsupportedVersion = errors.New("unsupported request metadata version")

type Origin string

const (
	OriginCaller             Origin = "caller"
	OriginShadow             Origin = "shadow"
	OriginClassifier         Origin = "classifier"
	OriginCacheEmbedding     Origin = "cache_embedding"
	OriginProbe              Origin = "probe"
	OriginPlayground         Origin = "playground"
	OriginBatchSettlement    Origin = "batch_settlement"
	OriginRetainedSettlement Origin = "retained_settlement"
)

func (o Origin) known() bool {
	switch o {
	case OriginCaller, OriginShadow, OriginClassifier, OriginCacheEmbedding, OriginProbe, OriginPlayground, OriginBatchSettlement, OriginRetainedSettlement:
		return true
	default:
		return false
	}
}

func (o Origin) Keyless() bool {
	return o == OriginShadow || o == OriginProbe || o == OriginPlayground
}

func (o Origin) derivesFromParent() bool {
	return o == OriginShadow || o == OriginClassifier || o == OriginCacheEmbedding || o == OriginBatchSettlement || o == OriginRetainedSettlement
}

func validateDelegation(event *Event) error {
	if event.AgentPrincipalID == "" && event.MemberPrincipalID == "" && event.DelegationPairDigest == "" {
		return nil
	}
	if _, err := uuid.Parse(event.AgentPrincipalID); err != nil || !delegationDigestPattern.MatchString(event.DelegationPairDigest) || event.Origin.Keyless() || event.APIKeyID == "" {
		return errors.New("request metadata delegation attribution is invalid")
	}
	if event.MemberPrincipalID != "" {
		if _, err := uuid.Parse(event.MemberPrincipalID); err != nil {
			return errors.New("request metadata delegation member is invalid")
		}
	}
	return nil
}

type CacheLookupReason string

const (
	CacheLookupNoStore         CacheLookupReason = "no_store"
	CacheLookupRefresh         CacheLookupReason = "refresh"
	CacheLookupMultipleChoices CacheLookupReason = "multiple_choices"
	CacheLookupUnavailable     CacheLookupReason = "backend_unavailable"
)

type Event struct {
	TrainingTokens          *int64                     `json:"training_tokens,omitempty"`
	StorageByteSeconds      *string                    `json:"storage_byte_seconds,omitempty"`
	CacheTokenSeconds       *string                    `json:"cache_token_seconds,omitempty"`
	ContainerSessions       map[string]int64           `json:"container_sessions,omitempty"`
	TraceID                 string                     `json:"trace_id,omitempty"`
	CacheLookupReason       CacheLookupReason          `json:"cache_lookup_reason,omitempty"`
	CacheResult             string                     `json:"cache_result,omitempty"`
	EvaluatorGuardrailID    *string                    `json:"evaluator_guardrail_id,omitempty"`
	BudgetBoundary          string                     `json:"budget_boundary,omitempty"`
	Version                 int                        `json:"version"`
	EventID                 string                     `json:"event_id"`
	RequestID               string                     `json:"request_id"`
	RuntimeGenerationID     string                     `json:"runtime_generation_id"`
	EndUserDigest           string                     `json:"end_user_digest,omitempty"`
	APIKeyID                string                     `json:"api_key_id"`
	AgentPrincipalID        string                     `json:"agent_principal_id,omitempty"`
	MemberPrincipalID       string                     `json:"member_principal_id,omitempty"`
	DelegationPairDigest    string                     `json:"delegation_pair_digest,omitempty"`
	Attribution             map[string]string          `json:"attribution,omitempty"`
	Origin                  Origin                     `json:"origin,omitempty"`
	ParentRequestID         *string                    `json:"parent_request_id,omitempty"`
	GuardrailDecisions      []guardrailpolicy.Evidence `json:"guardrail_decisions,omitempty"`
	BudgetGroupID           *string                    `json:"budget_group_id"`
	ProviderID              *string                    `json:"provider_id"`
	RouteSlug               string                     `json:"route_slug"`
	UpstreamModel           *string                    `json:"upstream_model"`
	Operation               string                     `json:"operation"`
	Surface                 string                     `json:"surface"`
	RequestStartedAt        time.Time                  `json:"request_started_at"`
	RequestCompletedAt      time.Time                  `json:"request_completed_at"`
	HTTPOutcomePending      bool                       `json:"http_outcome_pending,omitempty"`
	ObservedAt              time.Time                  `json:"observed_at"`
	StatusCode              *int                       `json:"status_code"`
	ErrorClass              *string                    `json:"error_class"`
	Committed               bool                       `json:"committed"`
	LatencyMS               int64                      `json:"latency_ms"`
	FirstByteMS             *int64                     `json:"first_byte_ms"`
	InputTokens             *int64                     `json:"input_tokens"`
	OutputTokens            *int64                     `json:"output_tokens"`
	CachedInputTokens       *int64                     `json:"cached_input_tokens"`
	CacheWriteInputTokens   *int64                     `json:"cache_write_input_tokens"`
	CacheWrite5MInputTokens *int64                     `json:"cache_write_5m_input_tokens"`
	CacheWrite1HInputTokens *int64                     `json:"cache_write_1h_input_tokens"`
	AudioInputTokens        *int64                     `json:"audio_input_tokens"`
	CachedAudioInputTokens  *int64                     `json:"cached_audio_input_tokens"`
	AudioOutputTokens       *int64                     `json:"audio_output_tokens"`
	ImageInputTokens        *int64                     `json:"image_input_tokens"`
	CachedImageInputTokens  *int64                     `json:"cached_image_input_tokens"`
	ImageOutputTokens       *int64                     `json:"image_output_tokens"`
	MediaUnits              *string                    `json:"media_units"`
	ToolCalls               map[string]int64           `json:"tool_calls,omitempty"`
	Batch                   bool                       `json:"batch,omitempty"`
	UsageComplete           bool                       `json:"usage_complete"`
	Unpriced                bool                       `json:"unpriced"`
	PayloadCaptured         bool                       `json:"payload_captured"`
	Attempts                []Attempt                  `json:"attempts"`
}

type Attempt struct {
	Execution          *ExecutionReference        `json:"execution,omitempty"`
	GuardrailDecisions []guardrailpolicy.Evidence `json:"guardrail_decisions,omitempty"`
	Routing            *Routing                   `json:"routing,omitempty"`
	ID                 string                     `json:"id"`
	Ordinal            int                        `json:"ordinal"`
	ProviderID         string                     `json:"provider_id"`
	ProviderRequestID  string                     `json:"provider_request_id,omitempty"`
	UpstreamModel      string                     `json:"upstream_model"`
	StartedAt          time.Time                  `json:"started_at"`
	CompletedAt        time.Time                  `json:"completed_at"`
	StatusCode         *int                       `json:"status_code"`
	ErrorClass         *string                    `json:"error_class"`
	Committed          bool                       `json:"committed"`
	LatencyMS          int64                      `json:"latency_ms"`
	FirstByteMS        *int64                     `json:"first_byte_ms"`
	Usage              *AttemptUsage              `json:"usage,omitempty"`
	*InputEstimate
	ModelFamily string `json:"model_family,omitempty"`
}

type InputEstimate struct {
	Tokens     int64              `json:"estimated_input_tokens"`
	Provenance EstimateProvenance `json:"estimate_provenance"`
}

func (e *InputEstimate) Columns() (*int64, EstimateProvenance) {
	if e == nil {
		return nil, ""
	}
	return &e.Tokens, e.Provenance
}

type EstimateProvenance string

const (
	EstimateTokenizer  EstimateProvenance = "tokenizer"
	EstimateCalibrated EstimateProvenance = "calibrated"
	EstimateHeuristic  EstimateProvenance = "heuristic"
)

var delegationDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var modelFamilyPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func ValidEstimate(estimate *InputEstimate, family string) bool {
	return checkEstimate(estimate, family) == nil
}

func checkEstimate(estimate *InputEstimate, family string) error {
	if estimate != nil {
		if estimate.Tokens < 0 {
			return errors.New("input estimate is negative")
		}
		if estimate.Provenance != EstimateTokenizer && estimate.Provenance != EstimateCalibrated && estimate.Provenance != EstimateHeuristic {
			return errors.New("estimate provenance is unknown")
		}
	}
	if family != "" && !modelFamilyPattern.MatchString(family) {
		return errors.New("model family is malformed")
	}
	return nil
}

type AttemptUsage struct {
	UsageQuantities
	Evidence UsageEvidence
	Deferred bool
}

type UsageQuantities struct {
	InvocationCount    *int64           `json:"invocation_count,omitempty"`
	TrainingTokens     *int64           `json:"training_tokens,omitempty"`
	StorageByteSeconds *string          `json:"storage_byte_seconds,omitempty"`
	CacheTokenSeconds  *string          `json:"cache_token_seconds,omitempty"`
	ContainerSessions  map[string]int64 `json:"container_sessions,omitempty"`

	InputTokens             *int64           `json:"input_tokens"`
	OutputTokens            *int64           `json:"output_tokens"`
	CachedInputTokens       *int64           `json:"cached_input_tokens"`
	CacheWriteInputTokens   *int64           `json:"cache_write_input_tokens"`
	CacheWrite5MInputTokens *int64           `json:"cache_write_5m_input_tokens"`
	CacheWrite1HInputTokens *int64           `json:"cache_write_1h_input_tokens"`
	AudioInputTokens        *int64           `json:"audio_input_tokens"`
	CachedAudioInputTokens  *int64           `json:"cached_audio_input_tokens"`
	AudioOutputTokens       *int64           `json:"audio_output_tokens"`
	ImageInputTokens        *int64           `json:"image_input_tokens"`
	CachedImageInputTokens  *int64           `json:"cached_image_input_tokens"`
	ImageOutputTokens       *int64           `json:"image_output_tokens"`
	MediaUnits              *string          `json:"media_units"`
	ToolCalls               map[string]int64 `json:"tool_calls,omitempty"`
	Batch                   bool             `json:"batch,omitempty"`
}

type PromptReference struct {
	ID         string `json:"id"`
	RevisionID string `json:"revision_id"`
}

func (p *PromptReference) validate() error {
	if p == nil {
		return nil
	}
	if _, err := uuid.Parse(p.ID); err != nil {
		return errors.New("routing.prompt.id is invalid")
	}
	if _, err := uuid.Parse(p.RevisionID); err != nil {
		return errors.New("routing.prompt.revision_id is invalid")
	}
	return nil
}

type Routing struct {
	Prompt               *PromptReference     `json:"prompt,omitempty"`
	Cache                *CacheEvidence       `json:"cache,omitempty"`
	BudgetExempt         bool                 `json:"budget_exempt,omitempty"`
	CredentialSource     string               `json:"credential_source,omitempty"`
	Interaction          *InteractionEvidence `json:"interaction,omitempty"`
	Policy               *json.RawMessage     `json:"policy,omitempty"`
	Mode                 *string              `json:"mode,omitempty"`
	FirstOutputMS        *int64               `json:"first_output_ms,omitempty"`
	StreamedOutputTokens *int64               `json:"streamed_output_tokens,omitempty"`
	CredentialSlotID     *string              `json:"credential_slot_id"`
	CredentialVersionID  *string              `json:"credential_version_id"`
	ProviderRevisionID   string               `json:"provider_revision_id"`
	PricingRevisionID    *string              `json:"pricing_revision_id"`
	Leg                  *RouteLeg            `json:"leg,omitempty"`
	Selector             *string              `json:"selector,omitempty"`
	Retry                *int                 `json:"retry,omitempty"`
	Budgets              []string             `json:"budgets,omitempty"`
	Baseline             *Baseline            `json:"baseline,omitempty"`
}

type Baseline struct {
	ProviderID    string  `json:"provider_id"`
	UpstreamModel string  `json:"upstream_model"`
	VendorID      *string `json:"vendor_id,omitempty"`
}

type RouteLeg struct {
	Route      string `json:"route"`
	RevisionID string `json:"revision_id"`
	Via        LegVia `json:"via"`
}

type LegVia string

const (
	ViaSelector LegVia = "selector"
	ViaFallback LegVia = "fallback"
)

const maxAttemptBudgets = 3

func Encode(e *Event) ([]byte, error) {
	envelope := *e
	envelope.Version = WireVersion
	if envelope.Attempts == nil {
		envelope.Attempts = []Attempt{}
	}
	payload, err := json.Marshal(&envelope)
	if err != nil {
		return nil, fmt.Errorf("encode request metadata event: %w", err)
	}
	return payload, nil
}
