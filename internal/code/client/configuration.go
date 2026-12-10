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
	version, format, configuration, renderErr := func() (string, string, string, error) {
		switch client {
		case codeadapter.ClientCodex:
			_, paid := offers.paidProtocol(route, model, client)
			return codex.ClientVersion, "toml", codexConfiguration(baseURL, model, !paid), nil
		case codeadapter.ClientClaudeCode:
			if platform == "windows" {
				return codeadapter.ClaudeCodeVersion, "powershell", claudeCodePowerShellConfiguration(baseURL, model, *plan, *small), nil
			}
			return codeadapter.ClaudeCodeVersion, "shell", claudeCodeConfiguration(baseURL, model, *plan, *small), nil
		case codeadapter.ClientOpenCode:
			text, err := openCodeConfiguration(route, adapters, offers, through, native, baseURL, model, *plan, *small)
			return codeadapter.OpenCodeVersion, "json", text, err
		}
		return "", "", "", nil
	}()
	file, nativeInstructions := platformInstructions(client, platform)
	instructions := nativeInstructions + routeInstructions(route, client, adapters)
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
// model unless another native one is selected. Codex takes neither.
func companionModel(client, field, role, selected, model string, native []string) (*string, error) {
	switch {
	case client == codeadapter.ClientCodex && selected != "":
		return nil, problem.Invalid(field, "Codex takes no separate "+role+" model.")
	case client == codeadapter.ClientCodex:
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

var clientNames = map[string]string{codeadapter.ClientCodex: "Codex", codeadapter.ClientClaudeCode: "Claude Code", codeadapter.ClientOpenCode: "OpenCode"}

func platformInstructions(client, platform string) (*string, string) {
	const posixKey = "Export OLP_API_KEY in the shell that starts the client. "
	const windowsKey = "Set $env:OLP_API_KEY in the PowerShell session that starts the client. "
	switch client {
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

func routeInstructions(route code.Route, client string, adapters []code.Adapter) string {
	return func() string {
		if route.ChatToAntigravity && slices.Contains(adapters, code.AdapterAntigravity) {
			return " This published route enables the controlled Antigravity Gemini target for Chat text and function tools over HTTP/SSE. Signed thought state, reasoning controls, media and server tools are refused. Client identity and prompt compatibility remain disabled. Current-model tool acceptance and live subscription qualification remain pending."
		}
		return ""
	}() + func() string {
		if client == codeadapter.ClientOpenCode && route.ChatToCodex && slices.Contains(adapters, code.AdapterCodex) {
			return " This published route explicitly translates Chat text and function tool workflows through Codex Responses. Reasoning effort values none, minimal, low, medium, high, xhigh and max map to Responses. Signed reasoning, media, server-owned state and unsupported required semantics are refused. Identity compatibility requires its independent opt-in. Current OpenCode client and live subscription acceptance remain unqualified."
		}
		if client == codeadapter.ClientClaudeCode && route.MessagesToCodex && slices.Contains(adapters, code.AdapterCodex) {
			return " This published route enables Messages text and tool use through Codex accounts. Explicit low, medium, high, xhigh and max reasoning effort is supported. Numeric reasoning budgets have no exact Responses representation. Signed thinking, beta features and other unsupported required semantics are refused. Prompt text is preserved, and identity and prompt compatibility remain disabled."
		}
		return ""
	}() + func() string {
		if route.ModelRewriting {
			return " Outside configured model pools, published aliases rewrite only model identifiers to their exact native targets. Existing conversations retain their pinned targets while authorized."
		}
		return ""
	}() + func() string {
		if len(route.ModelPools) > 0 {
			return " Published model pools permit ordered alternate native models only after proven nonexecution and portable state. Exact selection remains the default outside these pools. Model and account availability, current authorization and budgets still apply. Existing conversations retain the recovered exact target while published and authorized."
		}
		return ""
	}()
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
