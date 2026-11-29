package abi

import "encoding/json"

const Version = 2

const (
	ExportVersion = "olp_abi_version"
	ExportAlloc   = "olp_alloc"
	ExportCall    = "olp_call"
)

const (
	HostModule = "olp"
	HostCall   = "host_call"
)

const (
	MethodManifest       = "manifest"
	MethodSign           = "sign"
	MethodGrantStart     = "grant_start"
	MethodGrantExchange  = "grant_exchange"
	MethodGrantPoll      = "grant_poll"
	MethodGrantRefresh   = "grant_refresh"
	MethodRoutePredicate = "route_predicate"
	MethodGuardrail      = "guardrail"
)

const (
	CapabilityLog  = "log"
	CapabilityHTTP = "http"
)

const (
	CodeInvalidRequest    = "invalid_request"
	CodeUnknownMethod     = "unknown_method"
	CodeInternal          = "internal"
	CodeStateMismatch     = "state_mismatch"
	CodeOriginNotApproved = "origin_not_approved"
	CodeHTTPFailed        = "http_failed"
	CodeInvalidGrant      = "invalid_grant"

	CodeAuthorizationPending = "authorization_pending"
	CodeSlowDown             = "slow_down"
	CodeAccessDenied         = "access_denied"
	CodeExpiredToken         = "expired_token"
)

type Request struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

type Capabilities struct {
	Guardrail      bool `json:"guardrail,omitempty"`
	RoutePredicate bool `json:"route_predicate,omitempty"`
}

type Manifest struct {
	Name         string       `json:"name"`
	Version      string       `json:"version"`
	Description  string       `json:"description,omitempty"`
	Origins      []string     `json:"origins"`
	Capabilities Capabilities `json:"capabilities,omitempty"`
	Profiles     []Profile    `json:"profiles,omitempty"`
}

type Profile struct {
	ID      string               `json:"id"`
	Label   string               `json:"label"`
	Dialect string               `json:"dialect"`
	Options []Option             `json:"options,omitempty"`
	Hosting Hosting              `json:"hosting"`
	Signing bool                 `json:"signing,omitempty"`
	Grant   *GrantAuthentication `json:"grant,omitempty"`
}

type Option struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
}

type GrantAuthentication struct {
	Facts []string `json:"facts,omitempty"`
	Input string   `json:"input,omitempty"`
}

const GrantInputSecret = "secret"

type Hosting struct {
	Address        string            `json:"address"`
	Headers        map[string]string `json:"headers,omitempty"`
	Query          map[string]string `json:"query,omitempty"`
	Envelope       *Envelope         `json:"envelope,omitempty"`
	Rewrites       []Rewrite         `json:"rewrites,omitempty"`
	Discovery      *Discovery        `json:"discovery,omitempty"`
	Classification []FailureRule     `json:"classification,omitempty"`
	ForceStreaming bool              `json:"force_streaming,omitempty"`
}

type Envelope struct {
	Request  string            `json:"request,omitempty"`
	Fields   map[string]string `json:"fields,omitempty"`
	Response string            `json:"response,omitempty"`
}

type Rewrite struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value,omitempty"`
}

const (
	RewriteSet     = "set"
	RewriteDefault = "default"
	RewriteDelete  = "delete"
)

const (
	CredentialPlaceholder = "{credential}"
	ModelPlaceholder      = "{model}"
)

type Discovery struct {
	Path       string      `json:"path"`
	Models     string      `json:"models"`
	ID         string      `json:"id"`
	Pagination *Pagination `json:"pagination,omitempty"`
}

type Pagination struct {
	Parameter string `json:"parameter"`
	Cursor    string `json:"cursor"`
	More      string `json:"more,omitempty"`
}

type FailureRule struct {
	Status int    `json:"status,omitempty"`
	Code   string `json:"code,omitempty"`
	Type   string `json:"type,omitempty"`
	Class  string `json:"class"`
}

const (
	ClassCredential    = "credential"
	ClassRateLimited   = "rate_limited"
	ClassRetryable     = "retryable"
	ClassTerminal      = "terminal"
	ClassContentFilter = "content_filter"
)

type SignRequest struct {
	Profile    string              `json:"profile"`
	Options    map[string]string   `json:"options,omitempty"`
	Method     string              `json:"method"`
	URL        string              `json:"url"`
	Header     map[string][]string `json:"header"`
	Body       []byte              `json:"body,omitempty"`
	Credential string              `json:"credential"`
}

type SignResult struct {
	Headers map[string]string `json:"headers"`
}

type GrantStart struct {
	Profile string            `json:"profile"`
	Options map[string]string `json:"options,omitempty"`
}

type GrantAuthorization struct {
	URL     string               `json:"url,omitempty"`
	Device  *DeviceAuthorization `json:"device,omitempty"`
	Session string               `json:"session"`
}

type DeviceAuthorization struct {
	VerificationURL string `json:"verification_url"`
	UserCode        string `json:"user_code"`
	ExpiresIn       int64  `json:"expires_in"`
	Interval        int64  `json:"interval,omitempty"`
}

type GrantExchange struct {
	Profile string            `json:"profile"`
	Options map[string]string `json:"options,omitempty"`
	Session string            `json:"session"`
	Input   string            `json:"input"`
}

type GrantPoll struct {
	Profile string            `json:"profile"`
	Options map[string]string `json:"options,omitempty"`
	Session string            `json:"session"`
}

type Grant struct {
	AccessToken  string            `json:"access_token"`
	RefreshToken string            `json:"refresh_token,omitempty"`
	ExpiresIn    int64             `json:"expires_in,omitempty"`
	Principal    string            `json:"principal"`
	Facts        map[string]string `json:"facts,omitempty"`
}

type GrantRefresh struct {
	Profile      string            `json:"profile"`
	Options      map[string]string `json:"options,omitempty"`
	RefreshToken string            `json:"refresh_token"`
	Facts        map[string]string `json:"facts,omitempty"`
}

type RoutePredicate struct {
	Route            string   `json:"route"`
	Selector         string   `json:"selector"`
	Operation        string   `json:"operation"`
	InputTokens      int64    `json:"input_tokens"`
	OutputTokens     *int64   `json:"output_tokens,omitempty"`
	Streaming        bool     `json:"streaming"`
	Tools            bool     `json:"tools"`
	Modalities       []string `json:"modalities,omitempty"`
	StructuredOutput bool     `json:"structured_output"`
	ReasoningEffort  string   `json:"reasoning_effort,omitempty"`
}

type RouteVerdict struct {
	Match bool `json:"match"`
}

type GuardrailSegment struct {
	ID        string `json:"id"`
	Role      string `json:"role,omitempty"`
	Text      string `json:"text"`
	Kind      string `json:"kind,omitempty"`
	ToolName  string `json:"tool_name,omitempty"`
	Untrusted bool   `json:"untrusted,omitempty"`
}

type GuardrailRequest struct {
	Guardrail string             `json:"guardrail"`
	Phase     string             `json:"phase"`
	RequestID string             `json:"request_id"`
	Route     string             `json:"route,omitempty"`
	Segments  []GuardrailSegment `json:"segments"`
}

type GuardrailRedaction struct {
	Segment     string `json:"segment"`
	Start       int    `json:"start"`
	End         int    `json:"end"`
	Replacement string `json:"replacement"`
}

type GuardrailVerdict struct {
	Action     string               `json:"action"`
	Categories []string             `json:"categories,omitempty"`
	Redactions []GuardrailRedaction `json:"redactions,omitempty"`
}

type HTTPRequest struct {
	Method string              `json:"method"`
	URL    string              `json:"url"`
	Header map[string][]string `json:"header,omitempty"`
	Body   []byte              `json:"body,omitempty"`
}

type HTTPResponse struct {
	Status int                 `json:"status,omitempty"`
	Header map[string][]string `json:"header,omitempty"`
	Body   []byte              `json:"body,omitempty"`
}

type LogRecord struct {
	Level   string            `json:"level"`
	Message string            `json:"message"`
	Attrs   map[string]string `json:"attrs,omitempty"`
}

func Pack(ptr, size uint32) uint64 { return uint64(ptr)<<32 | uint64(size) }

func Unpack(packed uint64) (ptr, size uint32) { return uint32(packed >> 32), uint32(packed) }
