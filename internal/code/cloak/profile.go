package cloak

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

type Profile string

const (
	ProfileNone          Profile = "none"
	ProfileClaudeCodeCLI Profile = "claude-code-cli"
	ProfileCodexCLI      Profile = "codex-cli"
	ProfileAntigravity   Profile = "antigravity"
	ProfileOpenCodeCLI   Profile = "opencode-cli"
	ProfileOpenDesignGo  Profile = "opendesign-go"
	ProfileKimiCode      Profile = "kimi-code"
	ProfileZhipuGLM      Profile = "zhipu-glm"
	ProfileQwenPlan      Profile = "qwen-plan"
	ProfileMiniMaxPlan   Profile = "minimax-plan"
)

type RequestInput struct {
	Profile          Profile
	Method           string
	Path             string
	Query            string
	Headers          http.Header
	Body             []byte
	AccountID        string
	AccountUUID      string
	SessionID        string
	ConversationID   string
	UpstreamKey      string
	Model            string
	ServiceTier      string
	ProjectID        string
	WorkingDir       string
	PrevRequestID    string
	TurnState        string
	IsOAuth          bool
	IsTranslated     bool
	IsWebSocket      bool
	IsSubagent       bool
	Stream           bool
	CompressZstd     bool
	KeepCallerSystem bool
	ClaudeCodeNative bool
	CodexNative      bool
	Now              time.Time
}

type ResponseUncloaker interface {
	UncloakUnary(status int, body []byte) (int, []byte, error)
	UncloakSSEFrame(frame sse.RawFrame) ([]byte, error)
	UncloakSSEData(data []byte) ([]byte, error)
}

type CloakedRequest struct {
	Headers        http.Header
	wireHeaders    map[string]string
	HeaderOrder    func(method, requestTarget string) []string
	Query          string
	Body           []byte
	ContentEncoded string
	SessionID      string
	Uncloaker      ResponseUncloaker
}

type openCodeIDGenerator struct {
	mu      sync.Mutex
	lastMS  int64
	counter int64
}

type Engine struct {
	turnStates    *turnStateStore
	sessionOwners *sessionOwnerStore
	zstdRefusals  *zstdSuppressionCache
	betaGuard     *betaSuppressionCache
	datePins      *datePinStore
	clock         func() time.Time
	openCodeID    openCodeIDGenerator
	allowlistMu   sync.RWMutex
	betaAllowlist map[string]bool
}

func NewEngine(clock func() time.Time) *Engine {
	if clock == nil {
		clock = time.Now
	}
	return &Engine{
		turnStates:    newTurnStateStoreWithClock(clock),
		sessionOwners: newSessionOwnerStore(clock),
		zstdRefusals:  newZstdSuppressionCache(clock),
		betaGuard:     newBetaSuppressionCache(clock),
		datePins:      newDatePinStore(),
		clock:         clock,
	}
}

// SetBetaPassthroughAllowlist configures the non-managed Anthropic-Beta tokens
// that callers are permitted to pass through to upstream Claude requests.
// Invalidly formatted tokens are ignored.
func (e *Engine) SetBetaPassthroughAllowlist(tokens []string) {
	if e == nil {
		return
	}
	allowed := make(map[string]bool, len(tokens))
	for _, raw := range tokens {
		tok := strings.TrimSpace(raw)
		if isValidClaudeBetaToken(tok) && !managedClaudeBetas[tok] {
			allowed[tok] = true
		}
	}
	e.allowlistMu.Lock()
	e.betaAllowlist = allowed
	e.allowlistMu.Unlock()
}

func (e *Engine) betaPassthroughAllowlist() map[string]bool {
	if e == nil {
		return nil
	}
	e.allowlistMu.RLock()
	defer e.allowlistMu.RUnlock()
	if len(e.betaAllowlist) == 0 {
		return nil
	}
	return maps.Clone(e.betaAllowlist)
}

func (e *Engine) CaptureTurnState(accountID, sessionID string, headers http.Header) {
	if e == nil {
		return
	}
	if e.sessionOwners != nil && strings.TrimSpace(getHeaderCI(headers, "X-Codex-Turn-State")) != "" {
		e.sessionOwners.Claim(accountID, sessionID)
	}
	if e.turnStates == nil {
		return
	}
	e.turnStates.Capture(accountID, sessionID, headers)
}

func (e *Engine) RecordBetaRefusal(upstreamKey string, status int, body []byte) []string {
	if e == nil || e.betaGuard == nil {
		return nil
	}
	return e.betaGuard.RecordRefusal(upstreamKey, status, body)
}

func (e *Engine) ActiveSuppressedBetaCount() int {
	if e == nil || e.betaGuard == nil {
		return 0
	}
	return e.betaGuard.ActiveCount()
}

func (e *Engine) RecordZstdRefusal(upstreamKey string) {
	if e == nil || e.zstdRefusals == nil {
		return
	}
	e.zstdRefusals.Record(upstreamKey)
}

func (e *Engine) ZstdSuppressed(upstreamKey string) bool {
	if e == nil || e.zstdRefusals == nil {
		return false
	}
	return e.zstdRefusals.Suppressed(upstreamKey)
}

func (e *Engine) now(override time.Time) time.Time {
	if !override.IsZero() {
		return override
	}
	if e != nil && e.clock != nil {
		return e.clock()
	}
	return time.Now()
}

var crossClientExactHeaders = []string{
	"Originator",
	"Version",
	"Session-Id",
	"Session_id",
	"Thread-Id",
	"Conversation-Id",
	"Conversation_id",
	"Chatgpt-Account-Id",
	"X-App",
	"X-Client-App",
	"X-Client-Request-Id",
	"X-Session-Affinity",
	"X-Session-Id",
	"B3",
	"Traceparent",
	"Tracestate",
	"Referer",
	"Http-Referer",
	"X-Title",
	"X-Requested-With",
	"Dnt",
	"Sec-Gpc",
}

var crossClientPrefixes = []string{
	"x-claude-code-",
	"x-claude-remote-",
	"x-stainless-",
	"x-opencode-",
	"anthropic-",
	"x-anthropic-",
	"openai-",
	"x-openai-",
	"x-codex-",
	"x-msh-",
	"x-goog-",
	"sec-fetch-",
	"sec-ch-ua",
	"x-openrouter-",
	"x-cursor-",
	"x-windsurf-",
	"x-cline-",
	"x-roo-",
	"x-kilo-",
	"x-litellm-",
	"x-portkey-",
	"x-helicone-",
}

func SanitizeCrossClientHeaders(src http.Header, target Profile) http.Header {
	return sanitizeCrossClientHeaders(src, target)
}

func sanitizeCrossClientHeaders(src http.Header, target Profile) http.Header {
	out := make(http.Header, len(src))
	for k, vs := range src {
		if shouldStripCrossClientHeader(k, target) {
			continue
		}
		out[k] = slices.Clone(vs)
	}
	return out
}

func shouldStripCrossClientHeader(name string, target Profile) bool {
	if target == ProfileNone {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if keepHeaderForTarget(lower, target) {
		return false
	}
	for _, exact := range crossClientExactHeaders {
		if strings.EqualFold(lower, exact) {
			return true
		}
	}
	for _, prefix := range crossClientPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func keepHeaderForTarget(lower string, target Profile) bool {
	switch target {
	case ProfileClaudeCodeCLI:
		return strings.HasPrefix(lower, "anthropic-") ||
			strings.HasPrefix(lower, "x-anthropic-") ||
			strings.HasPrefix(lower, "x-claude-code-") ||
			strings.HasPrefix(lower, "x-claude-remote-") ||
			strings.HasPrefix(lower, "x-stainless-") ||
			lower == "x-app" || lower == "x-client-app" || lower == "x-client-request-id"
	case ProfileCodexCLI:
		return strings.HasPrefix(lower, "openai-") ||
			strings.HasPrefix(lower, "x-openai-") ||
			strings.HasPrefix(lower, "x-codex-") ||
			lower == "originator" || lower == "version" ||
			lower == "session-id" || lower == "session_id" || lower == "thread-id" ||
			lower == "chatgpt-account-id" || lower == "x-client-request-id"
	case ProfileAntigravity:
		return strings.HasPrefix(lower, "x-goog-")
	case ProfileOpenCodeCLI:
		return strings.HasPrefix(lower, "x-opencode-") ||
			strings.HasPrefix(lower, "anthropic-") ||
			lower == "b3" || lower == "traceparent" ||
			lower == "x-session-affinity" || lower == "x-session-id"
	case ProfileKimiCode:
		return strings.HasPrefix(lower, "x-msh-") || strings.HasPrefix(lower, "anthropic-")
	case ProfileZhipuGLM, ProfileQwenPlan, ProfileMiniMaxPlan, ProfileOpenDesignGo:
		return strings.HasPrefix(lower, "anthropic-")
	default:
		return false
	}
}
