package importdoc

import (
	"fmt"

	"github.com/tyk-swe/olp/internal/connectors"
)

// Settings applied when a source configuration omits them.
const (
	defaultAzureAPIVersion = "2024-10-21"
	defaultBedrockRegion   = "us-east-1"
	defaultVertexLocation  = "us-central1"
)

// WarnFunc records an import warning against a source document path.
type WarnFunc func(path, code, message string)

// APIKeyProvider describes a vendor API authenticated by API key, named after
// its kind.
func APIKeyProvider(kind connectors.Kind, endpoint string) ProviderSpec {
	return ProviderSpec{BaseName: string(kind), Kind: kind, AuthMode: connectors.AuthAPIKey, Endpoint: endpoint}
}

// AzureProvider describes an Azure OpenAI deployment. An empty apiVersion takes
// the default and is reported at apiVersionPath.
func AzureProvider(endpoint, deployment, apiVersion, apiVersionPath string, warn WarnFunc) ProviderSpec {
	return ProviderSpec{
		BaseName:   "azure-" + SanitizeName(deployment),
		Kind:       connectors.KindAzureOpenAI,
		AuthMode:   connectors.AuthAPIKey,
		Endpoint:   endpoint,
		Deployment: deployment,
		APIVersion: withDefault(apiVersion, defaultAzureAPIVersion, apiVersionPath, warn),
	}
}

// BedrockProvider describes a Bedrock region, using static credentials when the
// source carries a secret. An empty region takes the default and is reported at
// regionPath.
func BedrockProvider(endpoint, region, regionPath string, hasSecret bool, warn WarnFunc) ProviderSpec {
	authMode := connectors.AuthDefaultChain
	if hasSecret {
		authMode = connectors.AuthStatic
	}
	return ProviderSpec{
		BaseName:    "bedrock",
		Kind:        connectors.KindBedrock,
		AuthMode:    authMode,
		Endpoint:    endpoint,
		CloudRegion: withDefault(region, defaultBedrockRegion, regionPath, warn),
	}
}

// VertexProvider describes a Vertex AI project, using a service account when the
// source carries a secret. An empty location takes the default and is reported
// at locationPath.
func VertexProvider(endpoint, project, location, locationPath string, hasSecret bool, warn WarnFunc) ProviderSpec {
	authMode := connectors.AuthADC
	if hasSecret {
		authMode = connectors.AuthServiceAccount
	}
	return ProviderSpec{
		BaseName:     "vertex-ai",
		Kind:         connectors.KindVertexAI,
		AuthMode:     authMode,
		Endpoint:     endpoint,
		CloudProject: project,
		CloudRegion:  withDefault(location, defaultVertexLocation, locationPath, warn),
	}
}

// CompatibleProvider describes an OpenAI-compatible endpoint, which needs an API
// key only when the source carries a secret.
func CompatibleProvider(name, endpoint string, hasSecret bool) ProviderSpec {
	authMode := connectors.AuthNone
	if hasSecret {
		authMode = connectors.AuthAPIKey
	}
	return ProviderSpec{
		BaseName: SanitizeName(name),
		Kind:     connectors.KindOpenAICompatible,
		AuthMode: authMode,
		Endpoint: endpoint,
	}
}

// WarnStrippedSecret reports that the inline secret at fieldPath was dropped, if
// the provider needs a credential bound in its place.
func (p *Provider) WarnStrippedSecret(fieldPath string, warn WarnFunc) {
	if connectors.SecretRequired(p.spec.AuthMode) {
		warn(
			fieldPath,
			"inline_secret_stripped",
			fmt.Sprintf("Inline secret in %s was stripped; bind credential %s/primary during plan or apply.", fieldPath, p.Name),
		)
	}
}

func withDefault(value, fallback, path string, warn WarnFunc) string {
	if value != "" {
		return value
	}
	warn(path, "default_applied", fmt.Sprintf("Defaulted %s to %s.", path, fallback))
	return fallback
}
