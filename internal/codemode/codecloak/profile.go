package codecloak

import (
	"net/http"
	"strings"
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
	ProfileKimiCode      Profile = "kimi-code"
	ProfileZhipuGLM      Profile = "zhipu-glm"
	ProfileQwenPlan      Profile = "qwen-plan"
	ProfileMiniMaxPlan   Profile = "minimax-plan"
)

func ParseProfile(raw string) (Profile, bool) {
	switch Profile(strings.ToLower(strings.TrimSpace(raw))) {
	case "", ProfileNone:
		return ProfileNone, true
	case ProfileClaudeCodeCLI:
		return ProfileClaudeCodeCLI, true
	case ProfileCodexCLI:
		return ProfileCodexCLI, true
	case ProfileAntigravity:
		return ProfileAntigravity, true
	case ProfileOpenCodeCLI:
		return ProfileOpenCodeCLI, true
	case ProfileKimiCode:
		return ProfileKimiCode, true
	case ProfileZhipuGLM:
		return ProfileZhipuGLM, true
	case ProfileQwenPlan:
		return ProfileQwenPlan, true
	case ProfileMiniMaxPlan:
		return ProfileMiniMaxPlan, true
	default:
		return ProfileNone, false
	}
}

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
	Now              time.Time
}

type ResponseUncloaker interface {
	UncloakUnary(status int, body []byte) (int, []byte, error)
	UncloakSSEFrame(frame sse.RawFrame) ([]byte, error)
	UncloakSSEData(data []byte) ([]byte, error)
}

type CloakedRequest struct {
	Headers        http.Header
	WireHeaders    map[string]string
	HeaderOrder    func(method, requestTarget string) []string
	Query          string
	Body           []byte
	ContentEncoded string
	SessionID      string
	Uncloaker      ResponseUncloaker
}

type Engine struct {
	TurnStates *TurnStateStore
	BetaGuard  *BetaSuppressionCache
	DatePins   *DatePinStore
	Now        func() time.Time
}

func NewEngine() *Engine {
	return &Engine{
		TurnStates: NewTurnStateStore(),
		BetaGuard:  NewBetaSuppressionCache(),
		DatePins:   NewDatePinStore(),
		Now:        time.Now,
	}
}

func (e *Engine) now(override time.Time) time.Time {
	if !override.IsZero() {
		return override
	}
	if e != nil && e.Now != nil {
		return e.Now()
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
}

func SanitizeCrossClientHeaders(src http.Header, target Profile) http.Header {
	out := make(http.Header, len(src))
	for k, vs := range src {
		if shouldStripCrossClientHeader(k, target) {
			continue
		}
		out[k] = append([]string(nil), vs...)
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
			lower == "session-id" || lower == "thread-id" ||
			lower == "chatgpt-account-id" || lower == "x-client-request-id"
	case ProfileAntigravity:
		return strings.HasPrefix(lower, "x-goog-")
	case ProfileOpenCodeCLI:
		return strings.HasPrefix(lower, "x-opencode-") ||
			lower == "b3" || lower == "traceparent" ||
			lower == "x-session-affinity" || lower == "x-session-id"
	case ProfileKimiCode:
		return strings.HasPrefix(lower, "x-msh-") || strings.HasPrefix(lower, "anthropic-")
	case ProfileZhipuGLM, ProfileQwenPlan, ProfileMiniMaxPlan:
		return strings.HasPrefix(lower, "anthropic-")
	default:
		return false
	}
}
