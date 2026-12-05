package codeadapter

import (
	"strings"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeplans"
)

const (
	openCodeInferenceGoBase      = "https://opencode.ai/inference/go"
	openCodeInferenceGoOpenAI    = openCodeInferenceGoBase + "/openai/v1"
	openCodeInferenceGoAnthropic = openCodeInferenceGoBase + "/anthropic"
)

func openCodeGoVendor() Vendor {
	return Vendor{
		Adapter:       codemode.AdapterOpenCodeGo,
		Name:          "OpenCode Go",
		profiles:      []string{codeplans.OpenCodeGoProfile},
		manifest:      codeplans.OpenCodeGoManifest,
		KeyGrant:      true,
		credential:    keyCredential,
		modelProtocol: openCodeGoEndpoint,
		endpoints: []Endpoint{
			{ClientPath: "v1/chat/completions", UpstreamPath: "chat/completions", AlternateBaseURL: openCodeInferenceGoOpenAI, AlternateUpstreamPath: "chat/completions", Protocol: codemode.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/messages", UpstreamPath: "messages", AlternateBaseURL: openCodeInferenceGoAnthropic, AlternateUpstreamPath: "v1/messages", Protocol: codemode.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "X-Api-Key", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/responses", UpstreamPath: "responses", AlternateBaseURL: openCodeInferenceGoOpenAI, AlternateUpstreamPath: "responses", Protocol: codemode.ProtocolResponses, Operation: "responses", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientOpenCode, Provider: "opencode-go", URLSuffix: "/v1"}, {ID: ClientClaudeCode}},
		classify:        classifyOpenCodeGo,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"OpenCode Go's terms govern its use; OLP forwards this client's requests unmodified but cannot guarantee that OpenCode accepts pooled use."},
		clientNotes:     map[string][]string{ClientClaudeCode: {"OpenCode Go serves Anthropic Messages only for some models, such as MiniMax and Qwen, so Claude Code is offered only those."}},
	}
}

func openCodeGoEndpoint(model string) codemode.Protocol {
	switch model = strings.ToLower(model); {
	case strings.HasPrefix(model, "minimax"), strings.HasPrefix(model, "qwen"):
		return codemode.ProtocolMessages
	case strings.HasPrefix(model, "gpt"), strings.HasPrefix(model, "grok"):
		return codemode.ProtocolResponses
	}
	return codemode.ProtocolChat
}
