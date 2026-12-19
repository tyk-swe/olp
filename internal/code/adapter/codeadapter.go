package adapter

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	ClientCodex      = "codex"
	ClientClaudeCode = "claude-code"
	ClientOpenCode   = "opencode"
	ClientKimiCLI    = "kimi-code-cli"
	ClientQwenCode   = "qwen-code"
	ClientPi         = "pi"
)

const (
	ClaudeCodeVersion = "latest"
	OpenCodeVersion   = "latest"
)

type Transport uint8

const (
	HTTP Transport = 1 << iota
	WebSocket
)

type IdentityPolicy string

const (
	IdentityCodex  IdentityPolicy = "codex"
	IdentityClient IdentityPolicy = "client"
)

type ObservationPolicy string

const (
	ObserveUsage ObservationPolicy = "usage"
	ObserveCodex ObservationPolicy = "codex_allowance"
)

type Target string

const (
	TargetAntigravity Target = "antigravity"
	TargetGemini      Target = "gemini"
)

func (t Target) Gemini() bool {
	return t == TargetAntigravity || t == TargetGemini
}

func (t Target) Enabled(route code.Route) bool {
	return t == "" || t.Gemini() && route.Translates()
}

type Endpoint struct {
	Target                Target
	ClientPath            string
	UpstreamPath          string
	StreamUpstreamPath    string
	AlternateBaseURL      string
	AlternateUpstreamPath string
	Protocol              code.Protocol
	Operation             string
	Identity              IdentityPolicy
	CredentialHeader      string
	Observation           ObservationPolicy
	transports            Transport
}

func (e Endpoint) Supports(transport Transport) bool {
	return transport != 0 && e.transports&transport == transport
}

func (e Endpoint) Path(stream bool) string {
	if stream && e.StreamUpstreamPath != "" {
		return e.StreamUpstreamPath
	}
	return e.UpstreamPath
}

type Client struct {
	ID, Provider, URLSuffix string
	Protocol                code.Protocol
}

type Vendor struct {
	Adapter                 code.Adapter
	Name                    string
	KeyGrant                bool
	profiles                []string
	manifest                func() abi.Manifest
	endpoints               []Endpoint
	modelProtocol           func(model string) code.Protocol
	credential              func([]byte, string, string, Endpoint, time.Time) (code.Authorization, error)
	classify                func(Endpoint, int, []byte, http.Header, time.Time) (Classification, bool)
	initialRejection        func(Endpoint, int, []byte, http.Header, time.Time) (Rejection, bool)
	compatibilityOriginator func(code.Route) string
	allowanceSignals        map[string]AllowanceSignalInfo
	extra                   []string
	clients                 []Client
	enrollmentNotes, notes  []string
	clientNotes             map[string][]string
}

var vendors = []Vendor{
	codexVendor(),
	claudeVendor(),
	antigravityVendor(),
	openCodeGoVendor(),
	openDesignGoVendor(),
	zaiCodingVendor(),
	miniMaxPlanVendor(),
	kimiCodeVendor(),
	qwenTokenPlanVendor(),
}

func Validate() error { return validate(vendors) }

func validate(registry []Vendor) error {
	paths := map[string]Endpoint{}
	profiles := map[string]bool{}
	adapters := map[code.Adapter]bool{}
	for _, v := range registry {
		if v.Adapter == "" || adapters[v.Adapter] || v.credential == nil || v.manifest == nil || len(v.endpoints) == 0 {
			return fmt.Errorf("invalid code adapter %q", v.Adapter)
		}
		adapters[v.Adapter] = true
		for _, profile := range v.profiles {
			if _, ok := v.Address(profile); !ok || profiles[profile] {
				return fmt.Errorf("invalid code profile %q", profile)
			}
			profiles[profile] = true
		}
		seen := map[string]bool{}
		for _, e := range v.endpoints {
			if seen[e.ClientPath] || !e.valid() {
				return fmt.Errorf("invalid code endpoint %s/%s", v.Adapter, e.ClientPath)
			}
			if prior, ok := paths[e.ClientPath]; ok && (prior.Protocol != e.Protocol || prior.Identity != e.Identity || prior.Operation != e.Operation) {
				return fmt.Errorf("inconsistent code request semantics for %s", e.ClientPath)
			}
			seen[e.ClientPath], paths[e.ClientPath] = true, e
		}
	}
	return nil
}

func (e Endpoint) valid() bool {
	if e.Target != "" && (!e.Target.Gemini() || e.Protocol != code.ProtocolChat || e.transports != HTTP) {
		return false
	}
	if e.ClientPath == "" || e.UpstreamPath == "" || e.CredentialHeader == "" || e.transports == 0 || e.transports & ^(HTTP|WebSocket) != 0 {
		return false
	}
	if e.Identity != IdentityClient && e.Identity != IdentityCodex || e.Identity == IdentityCodex && e.Protocol != code.ProtocolResponses {
		return false
	}
	if e.Observation != ObserveUsage && e.Observation != ObserveCodex || e.Observation == ObserveCodex && e.Protocol != code.ProtocolResponses {
		return false
	}
	if e.Supports(WebSocket) && (e.Protocol != code.ProtocolResponses || e.Operation != "responses") {
		return false
	}
	switch e.Protocol {
	case code.ProtocolResponses:
		return e.Operation == "responses" || e.Operation == "responses/compact"
	case code.ProtocolMessages:
		return e.Operation == "messages"
	case code.ProtocolChat:
		return e.Operation == "chat/completions"
	}
	return false
}

func ForPath(path string) (Endpoint, bool) {
	for _, v := range vendors {
		if e, ok := v.Endpoint(path); ok {
			return e, true
		}
	}
	return Endpoint{}, false
}

func (v Vendor) Manifest() abi.Manifest {
	if v.manifest == nil {
		return abi.Manifest{}
	}
	return v.manifest()
}

func (v Vendor) CompatibilityOriginator(route code.Route) string {
	if v.compatibilityOriginator == nil {
		return ""
	}
	return v.compatibilityOriginator(route)
}

func (v Vendor) Endpoints() []Endpoint { return slices.Clone(v.endpoints) }

func (v Vendor) Endpoint(path string) (Endpoint, bool) {
	for _, e := range v.endpoints {
		if e.ClientPath == path {
			return e, true
		}
	}
	return Endpoint{}, false
}

func (v Vendor) Clients() []string {
	clients := make([]string, len(v.clients))
	for i, c := range v.clients {
		clients[i] = c.ID
	}
	return clients
}

func (v Vendor) Client(id string) (Client, bool) {
	for _, c := range v.clients {
		if c.ID == id {
			return c, true
		}
	}
	return Client{}, false
}

func (v Vendor) EnrollmentNotes() []string          { return slices.Clone(v.enrollmentNotes) }
func (v Vendor) Notes() []string                    { return slices.Clone(v.notes) }
func (v Vendor) ClientNotes(client string) []string { return slices.Clone(v.clientNotes[client]) }

var clientProtocols = map[string][]code.Protocol{
	ClientCodex:      {code.ProtocolResponses},
	ClientKimiCLI:    {code.ProtocolChat, code.ProtocolResponses, code.ProtocolMessages},
	ClientQwenCode:   {code.ProtocolChat, code.ProtocolResponses, code.ProtocolMessages},
	ClientPi:         {code.ProtocolChat, code.ProtocolMessages, code.ProtocolResponses},
	ClientClaudeCode: {code.ProtocolMessages},
	ClientOpenCode:   {code.ProtocolChat, code.ProtocolMessages, code.ProtocolResponses},
}

func Lookup(adapter code.Adapter) (Vendor, bool) {
	for _, v := range vendors {
		if v.Adapter == adapter {
			return v, true
		}
	}
	return runnerVendor(adapter)
}

func ForConnection(kind connectors.Kind, authMode connectors.AuthMode, profileID string) (Vendor, bool) {
	if kind == RunnerKind && authMode == RunnerAuth {
		return runnerVendor(code.Adapter(profileID))
	}
	if kind != connectors.KindPlugin || authMode != connectors.AuthGrant {
		return Vendor{}, false
	}
	for _, v := range vendors {
		if slices.Contains(v.profiles, profileID) {
			return v, true
		}
	}
	return Vendor{}, false
}

func Compare(a, b code.Adapter) int {
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b))
}

func rank(adapter code.Adapter) int {
	i := slices.IndexFunc(vendors, func(v Vendor) bool { return v.Adapter == adapter })
	if i < 0 {
		return len(vendors)
	}
	return i
}

func (v Vendor) Serves(p code.Protocol) bool {
	return slices.ContainsFunc(v.endpoints, func(e Endpoint) bool { return e.Protocol == p })
}

// SupportsClientProtocol checks a received request. Protocol selects a default
// for generated configurations, which can be narrower than native support.
func (v Vendor) SupportsClientProtocol(client string, protocol code.Protocol, model string) bool {
	_, ok := v.Client(client)
	return ok && slices.Contains(clientProtocols[client], protocol) && v.ServesModel(protocol, model)
}

func (v Vendor) Protocol(client, model string) (code.Protocol, bool) {
	c, ok := v.Client(client)
	if !ok {
		return "", false
	}
	protocols := clientProtocols[client]
	if c.Protocol != "" {
		protocols = []code.Protocol{c.Protocol}
	}
	for _, p := range protocols {
		if v.ServesModel(p, model) {
			return p, true
		}
	}
	return "", false
}

func (v Vendor) ServesModel(p code.Protocol, model string) bool {
	if !v.Serves(p) {
		return false
	}
	if v.modelProtocol != nil {
		return v.modelProtocol(model) == p
	}
	return true
}

func (v Vendor) Address(profileID string) (string, bool) {
	for _, p := range v.Manifest().Profiles {
		if p.ID == profileID && slices.Contains(v.profiles, profileID) {
			return p.Hosting.Address, true
		}
	}
	return "", false
}
