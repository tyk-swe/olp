package adapter

import (
	"regexp"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/connectors"
)

const (
	RunnerKind    connectors.Kind     = "code_plugin"
	RunnerAuth    connectors.AuthMode = "runner"
	runnerPattern                     = "^magpie-(chat|messages|responses|gemini)-[0-9a-f]{32}$"
)

var runnerID = regexp.MustCompile(runnerPattern)

func RunnerID(family string, protocol code.Protocol) (code.Adapter, bool) {
	if len(family) != 32 {
		return "", false
	}
	id := code.Adapter("magpie-" + string(protocol) + "-" + family)
	if !IsRunner(id) {
		return "", false
	}
	return id, true
}

func IsRunner(id code.Adapter) bool {
	return runnerID.MatchString(string(id))
}

func RunnerProtocol(id code.Adapter) code.Protocol {
	match := runnerID.FindStringSubmatch(string(id))
	if match == nil {
		return ""
	}
	return code.Protocol(match[1])
}

func runnerVendor(id code.Adapter) (Vendor, bool) {
	native := RunnerProtocol(id)
	if native == "" {
		return Vendor{}, false
	}
	protocol, target := runnerEndpoint(native)
	openCode := Client{ID: ClientOpenCode, Provider: "olp-" + string(id), URLSuffix: "/v1", Protocol: protocol}
	endpoint := func(path, operation string) Endpoint {
		return Endpoint{
			Target: target, ClientPath: path, UpstreamPath: path, Protocol: protocol, Operation: operation,
			Identity: IdentityClient, Observation: ObserveUsage, transports: HTTP,
		}
	}
	vendor := func(endpoints []Endpoint, clients ...Client) (Vendor, bool) {
		return Vendor{Adapter: id, Name: "Magpie", profiles: []string{string(id)}, endpoints: endpoints, clients: clients}, true
	}
	switch protocol {
	case code.ProtocolMessages:
		return vendor([]Endpoint{endpoint("v1/messages", "messages")}, Client{ID: ClientClaudeCode}, openCode)
	case code.ProtocolResponses:
		return vendor([]Endpoint{endpoint("responses", "responses"), endpoint("v1/responses", "responses")}, Client{ID: ClientCodex}, openCode)
	default:
		return vendor([]Endpoint{endpoint("v1/chat/completions", "chat/completions")}, openCode)
	}
}

func runnerEndpoint(native code.Protocol) (code.Protocol, Target) {
	if native == code.ProtocolGemini {
		return code.ProtocolChat, TargetGemini
	}
	return native, ""
}

func ServesPaidProtocol(profileID string, protocol code.Protocol, model string) bool {
	vendor, ok := ForConnection(RunnerKind, RunnerAuth, profileID)
	return ok && RunnerProtocol(vendor.Adapter) == protocol && vendor.ServesModel(protocol, model)
}
