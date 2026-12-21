// Package codeclient selects models and renders client configuration from a
// frozen route and its account offers. Publication and authorization stay in routes.
package client

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

// Request selects the configuration Generate produces. Empty
// fields take the route's default client, the first native model the route
// serves it, and that model for planning and background work.
type Request struct {
	Paired                                                     bool
	GatewayURL, Client, Platform, Model, PlanModel, SmallModel string
}

func Generate(route code.Route, offers Offers, in Request) (code.ClientConfiguration, error) {
	empty := code.ClientConfiguration{}
	if !route.Enabled || route.RevisionID == "" || !ids.ValidRouteSlug(route.Slug) {
		return empty, problem.Fail(409, "code_route_unpublished", "Publish an enabled code-mode route first.")
	}
	platform := cmp.Or(in.Platform, "linux")
	if !slices.Contains([]string{"linux", "macos", "windows"}, platform) {
		return empty, problem.Invalid("platform", "Choose Linux, macOS or Windows.")
	}
	if err := code.ValidateModels(route.Models); err != nil {
		return empty, problem.Invalid("models", err.Error())
	}
	if err := route.ValidateAliases(); err != nil {
		return empty, problem.Invalid("aliases", err.Error())
	}
	catalog := Catalog(route, offers)
	client, supported, native, adapters, err := clientModels(route, offers, catalog, in.Client)
	if err != nil {
		return empty, err
	}
	model := cmp.Or(in.Model, native[0])
	if !slices.Contains(native, model) {
		return empty, problem.Invalid("model", nativeModel)
	}
	plan, err := companionModel(client, "plan_model", "planning", in.PlanModel, model, native)
	if err != nil {
		return empty, err
	}
	small, err := companionModel(client, "small_model", "background", in.SmallModel, model, native)
	if err != nil {
		return empty, err
	}
	selected := []string{model}
	through, _ := offers.through(route, client, selected)
	for _, companion := range []struct {
		field string
		model *string
	}{{"plan_model", plan}, {"small_model", small}} {
		if companion.model == nil || slices.Contains(selected, *companion.model) {
			continue
		}
		selected = append(selected, *companion.model)
		var ok bool
		if through, ok = offers.through(route, client, selected); !ok {
			return empty, problem.Invalid(companion.field, "These models cannot share a conversation. Choose models from compatible subscriptions or only paid API targets.")
		}
	}
	baseURL, err := clientBaseURL(in.GatewayURL, route.BasePath())
	if err != nil {
		return empty, err
	}
	version, format, configuration, renderErr := renderClientConfiguration(renderContext{
		client: client, platform: platform, route: route, adapters: adapters, offers: offers,
		through: through, native: native, catalog: catalog, baseURL: baseURL, model: model, plan: plan, small: small,
	})
	file, nativeInstructions := platformInstructions(client, platform)
	instructions := pairedWarning(in.Paired) + nativeInstructions + routeInstructions(route, adapters)
	out := code.ClientConfiguration{
		Models: catalog,
		PaidModels: slices.Collect(func(yield func(string) bool) {
			for _, m := range catalog {
				if m.Paid && !yield(m.ID) {
					return
				}
			}
		}),
		RouteSlug: route.Slug, RevisionID: route.RevisionID, Revision: route.Revision, BaseURL: baseURL, NativeModels: native, Adapters: append([]code.Adapter{}, adapters...),
		Client: client, Platform: platform, File: file, Instructions: instructions, SupportedClients: supported, Model: model, PlanModel: plan, SmallModel: small,
		ClientVersion: version, Format: format, Configuration: configuration,
		QualificationGaps: append(qualificationGaps(adapters, client), "Generated configuration is not evidence of native platform startup or live subscription qualification."),
	}
	if renderErr != nil {
		return out, renderErr
	}
	researchErr := addResearchConfiguration(&out, route.Tools)
	return out, researchErr
}

func codexConfiguration(baseURL, model string, websockets bool) string {
	return fmt.Sprintf(`model_provider = "olp"
model = %s

[model_providers.olp]
name = "OpenAI"
base_url = %s
env_key = "OLP_API_KEY"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = %t
http_headers = { "X-OLP-Code-Model" = %s }
`, strconv.Quote(model), strconv.Quote(baseURL), websockets, strconv.Quote(model))
}

const nativeModel = "Choose a published model or exact alias this route serves for the client."

// companionModel returns a client's planning or background model: the main
// model unless another native one is selected. Only Claude Code and OpenCode use them.
func companionModel(client, field, role, selected, model string, native []string) (*string, error) {
	single := client != codeadapter.ClientClaudeCode && client != codeadapter.ClientOpenCode
	switch {
	case single && selected != "":
		return nil, problem.Invalid(field, clientNames[client]+" takes no separate "+role+" model.")
	case single:
		return nil, nil
	case selected == "":
		return &model, nil
	case !slices.Contains(native, selected):
		return nil, problem.Invalid(field, nativeModel)
	}
	return &selected, nil
}

// conjoin lists names in prose: "A", "A and B", "A, B and C".
func conjoin(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

var clientNames = map[string]string{
	codeadapter.ClientCodex:      "Codex",
	codeadapter.ClientClaudeCode: "Claude Code",
	codeadapter.ClientOpenCode:   "OpenCode",
	codeadapter.ClientKimiCLI:    "Kimi Code CLI",
	codeadapter.ClientQwenCode:   "Qwen Code",
	codeadapter.ClientPi:         "Pi",
}

func platformInstructions(client, platform string) (*string, string) {
	const posixKey = "Export OLP_API_KEY in the shell that starts the client. "
	const windowsKey = "Set $env:OLP_API_KEY in the PowerShell session that starts the client. "
	switch client {
	case codeadapter.ClientKimiCLI, codeadapter.ClientQwenCode, codeadapter.ClientPi:
		return singleModelInstructions(client, platform)
	case codeadapter.ClientCodex:
		const merge = ", update model and model_provider at the top level and replace only the model_providers.olp table. Merge the generated mcp_servers tables by name, preserving all other settings and servers. Do not append duplicate TOML keys or tables. Run codex. Regenerate this setup when changing models so the WebSocket model header stays in sync."
		if platform == "windows" {
			return new(`$env:CODEX_HOME\config.toml`), windowsKey + `In $env:CODEX_HOME\config.toml, or $HOME\.codex\config.toml when CODEX_HOME is unset` + merge
		}
		return new("$CODEX_HOME/config.toml"), posixKey + "In $CODEX_HOME/config.toml, or $HOME/.codex/config.toml when CODEX_HOME is unset" + merge
	case codeadapter.ClientClaudeCode:
		const merge = "This setup does not write your settings.json files. Merge companion mcpServers entries by name into .mcp.json in the project root, preserving other servers. Keep the ${OLP_API_KEY} reference unchanged and approve the project servers in Claude Code. Regenerate this setup to change the main, planning or background models."
		if platform == "windows" {
			return new("olp-claude.ps1"), windowsKey + `Save the PowerShell setup as olp-claude.ps1. Run . .\olp-claude.ps1, then run claude in the same PowerShell session. ` + merge
		}
		return new("olp-claude.sh"), posixKey + "Save the shell setup as olp-claude.sh. Run . ./olp-claude.sh in bash or zsh, then run claude in the same shell. " + merge
	case codeadapter.ClientOpenCode:
		const merge = "In opencode.json at the project root, update the generated model, small_model, enabled_providers and agent.plan.model fields, including when planning uses the main model. Merge provider entries by name, preserving other plan-agent settings, agents, tools and settings. Merge mcp entries by name and keep {env:OLP_API_KEY} references unchanged. If the project uses opencode.jsonc, merge there instead of creating a competing file. Run opencode from that project. Regenerate this setup to change models."
		if platform == "windows" {
			return new("opencode.json"), windowsKey + merge
		}
		return new("opencode.json"), posixKey + merge
	}
	return nil, ""
}

func pairedWarning(paired bool) string {
	if !paired {
		return ""
	}
	return "Warning! This route can send requests to a paired computer. Its owner can see your prompts, code, tool results, and replies, even when OLP translates between protocols. Only continue if you trust the owner.\n\n"
}

type renderContext struct {
	client   string
	platform string
	route    code.Route
	adapters []code.Adapter
	offers   Offers
	through  map[string]code.Adapter
	native   []string
	catalog  []code.Model
	baseURL  string
	model    string
	plan     *string
	small    *string
}

func renderClientConfiguration(rc renderContext) (string, string, string, error) {
	switch rc.client {
	case codeadapter.ClientCodex:
		websockets := slices.ContainsFunc(rc.catalog, func(entry code.Model) bool {
			return entry.ID == rc.model && slices.ContainsFunc(entry.Capabilities, func(capability code.ModelCapability) bool {
				return capability.Path == "responses" && slices.Contains(capability.Transports, "websocket")
			})
		})
		return codex.ClientVersion, "toml", codexConfiguration(rc.baseURL, rc.model, websockets), nil
	case codeadapter.ClientClaudeCode:
		if rc.platform == "windows" {
			return codeadapter.ClaudeCodeVersion, "powershell", claudeCodePowerShellConfiguration(rc.baseURL, rc.model, *rc.plan, *rc.small), nil
		}
		return codeadapter.ClaudeCodeVersion, "shell", claudeCodeConfiguration(rc.baseURL, rc.model, *rc.plan, *rc.small), nil
	case codeadapter.ClientKimiCLI:
		return "latest", "toml", kimiConfiguration(rc.baseURL, rc.model), nil
	case codeadapter.ClientQwenCode:
		text, err := qwenConfiguration(rc.baseURL, rc.model)
		return "latest", "json", text, err
	case codeadapter.ClientPi:
		text, err := piConfiguration(rc.baseURL, rc.model, rc.through[rc.model])
		return "latest", "json", text, err
	case codeadapter.ClientOpenCode:
		text, err := openCodeConfiguration(rc)
		return codeadapter.OpenCodeVersion, "json", text, err
	default:
		return "", "", "", nil
	}
}

func routeInstructions(route code.Route, adapters []code.Adapter) string {
	var b strings.Builder
	if route.Translates() && len(adapters) > 0 {
		b.WriteString(" This published route translates between client protocols over HTTP. Models whose subscription speaks another protocol are served through the shared transformed-route codecs, offered hosted tools are dropped, and reasoning levels map to the nearest level the upstream declares. Live subscription acceptance of translated traffic remains unqualified.")
	}
	if route.ModelRewriting {
		b.WriteString(" Outside configured model pools, published aliases rewrite only model identifiers to their exact native targets. Existing conversations retain their pinned targets while authorized.")
	}
	if len(route.ModelPools) > 0 {
		b.WriteString(" Published model pools permit ordered alternate native models only after proven nonexecution and portable state. Exact selection remains the default outside these pools. Model and account availability, current authorization and budgets still apply. Existing conversations retain the recovered exact target while published and authorized.")
	}
	return b.String()
}

func clientModels(route code.Route, offers Offers, catalog []code.Model, requested string) (string, []string, []string, []code.Adapter, error) {
	var supported []string
	for _, model := range catalog {
		for _, client := range model.Clients {
			if !slices.Contains(supported, client) {
				supported = append(supported, client)
			}
		}
	}
	if len(supported) == 0 {
		return "", nil, nil, nil, problem.Fail(409, "code_route_adapter_unsupported", "This route's accounts have no supported client.")
	}
	client := cmp.Or(requested, supported[0])
	if !slices.Contains(supported, client) {
		names := make([]string, len(supported))
		for i, c := range supported {
			names[i] = clientNames[c]
		}
		return "", nil, nil, nil, problem.Invalid("client", fmt.Sprintf("This route's accounts support %s.", conjoin(names)))
	}
	var native []string
	var adapters []code.Adapter
	for _, model := range catalog {
		if !slices.Contains(model.Clients, client) {
			continue
		}
		native = append(native, model.ID)
		for _, adapter := range offers.adapters(route, model.ID) {
			if declaration, _ := codeadapter.Lookup(adapter); routeReaches(route, declaration, client, model.ID) {
				if !slices.Contains(adapters, adapter) {
					adapters = append(adapters, adapter)
				}
			}
		}
	}
	slices.SortFunc(adapters, codeadapter.Compare)
	return client, supported, native, adapters, nil
}

func clientBaseURL(raw, path string) (string, error) {
	base, err := url.Parse(raw)
	if err != nil || base.Host == "" || base.User != nil || base.ForceQuery || base.RawQuery != "" || base.Fragment != "" || base.Opaque != "" {
		return "", problem.Invalid("gateway_url", "Use the public HTTPS gateway URL without credentials, query or fragment.")
	}
	local := base.Hostname() == "localhost"
	if ip := net.ParseIP(base.Hostname()); ip != nil {
		local = ip.IsLoopback()
	}
	if base.Scheme != "https" && !(base.Scheme == "http" && local) {
		return "", problem.Invalid("gateway_url", "Use HTTPS, or HTTP on loopback for local development.")
	}
	base.Path = strings.TrimRight(base.Path, "/") + path
	base.RawPath = ""
	return base.String(), nil
}
