package adapter

import (
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
)

func antigravityVendor() Vendor {
	return Vendor{
		Adapter:       code.AdapterAntigravity,
		Name:          "Antigravity",
		profiles:      []string{antigravity.ProfileID},
		manifest:      antigravity.Manifest,
		credential:    antigravityCredential,
		modelProtocol: antigravityModelProtocol,
		endpoints: []Endpoint{
			{ClientPath: "v1/chat/completions", UpstreamPath: "v1internal:generateContent", StreamUpstreamPath: "v1internal:streamGenerateContent", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP, Target: TargetAntigravity},
		},
		clients:  []Client{{ID: ClientOpenCode, Provider: "olp-antigravity", URLSuffix: "/v1", Protocol: code.ProtocolChat}},
		classify: classifyAntigravity,
		enrollmentNotes: []string{
			"Supply an authorized Google desktop OAuth client ID as the provider option. Complete masked enrollment with callback_url and client_secret JSON. Client secrets and refresh tokens remain encrypted.",
			"Enrollment verifies the Google subject and an existing cloudcode project. It does not onboard accounts or establish live inference, entitlement, allowance or hard token bounds.",
		},
		notes: []string{"Explicit chat_to_antigravity policy enables controlled Gemini text and function tools over HTTP or SSE. Signed reasoning, media and server tools are unsupported. Client identity and prompt compatibility remain disabled. Live subscription and OpenCode workflow qualification remain pending."},
	}
}

func antigravityModelProtocol(model string) code.Protocol {
	if strings.HasPrefix(model, "gemini-") {
		return code.ProtocolChat
	}
	return ""
}
