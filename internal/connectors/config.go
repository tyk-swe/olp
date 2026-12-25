package connectors

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/network"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

type Kind string

const (
	KindOpenAI           Kind = "openai"
	KindOpenAICompatible Kind = "openai_compatible"
	KindAnthropic        Kind = "anthropic"
	KindGemini           Kind = "gemini"
	KindAzureOpenAI      Kind = "azure_openai"
	KindVertexAI         Kind = "vertex_ai"
	KindBedrock          Kind = "bedrock"
	KindSageMaker        Kind = "sagemaker"
	KindWatsonx          Kind = "watsonx"
	KindAzureAISearch    Kind = Kind(ids.RetrievalAzure)
	KindPlugin           Kind = "plugin"
)

type Config struct {
	CredentialSource         string
	Network                  *network.Options
	Plugin                   *PluginProfile
	PluginOptions            map[string]string
	ProfileID                string
	ProfileRevision          string
	SemanticHeaders          map[string]string
	QuerySettings            map[string]string
	OperationDefaults        map[string]DefaultSet
	Bindings                 map[string]Binding
	Kind                     Kind
	AuthMode                 AuthMode
	Endpoint                 string
	CloudRegion              string
	CloudProject             string
	Deployment               string
	APIVersion               string
	VendorID                 string
	BatchStorage             *BatchStorage
	TuningDatasetURIPrefixes []string
	DocumentURIPrefixes      []string
	SigningService           string `json:"-"`
	CredentialHeaders        []string
	Models                   map[string]json.RawMessage
	ObservedPrincipal        string
	compiled                 *CompiledProfile
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var vertexIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@/-]{0,127}$`)
var cloudIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
var bedrockModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)

func ModelValid(kind Kind, model string) bool {
	if kind == KindSageMaker {
		return sagemakerModelValid(model)
	}
	if kind == KindWatsonx {
		return watsonxModelValid(model)
	}
	if kind == KindBedrock {
		return len(model) <= 2048 && bedrockModel.MatchString(model) && !strings.Contains(model, "..")
	}
	if kind == KindGemini || kind == KindVertexAI {
		return vertexIdentifier.MatchString(strings.TrimPrefix(model, "models/")) && !strings.HasSuffix(model, ".")
	}
	if kind == KindAzureOpenAI {
		return identifier.MatchString(strings.TrimPrefix(model, "models/")) && !strings.HasSuffix(model, ".")
	}
	return model != "" && !strings.ContainsAny(model, "\x00\r\n")
}

func (c Config) Model(model string) string {
	if c.compiled != nil {
		if resolved, ok := c.compiled.models[model]; ok {
			return resolved
		}
		if c.Kind == KindGemini || c.Kind == KindVertexAI || c.Kind == KindAzureOpenAI {
			return strings.TrimPrefix(model, "models/")
		}
		return model
	}
	return c.modelUncached(model)
}

func (c Config) modelUncached(model string) string {
	bound := boundModel(c, model)
	if c.Kind == KindGemini || c.Kind == KindVertexAI || c.Kind == KindAzureOpenAI {
		return strings.TrimPrefix(bound, "models/")
	}
	return bound
}

func boundModel(c Config, model string) string {
	if binding, ok := c.Bindings[model]; ok {
		if binding.Deployment != "" {
			return binding.Deployment
		}
		if binding.Model != "" {
			return binding.Model
		}
	}
	if deployment := modelDeployment(c.Models[model]); deployment != "" {
		return deployment
	}
	return model
}

func modelDeployment(metadata json.RawMessage) string {
	if len(metadata) == 0 {
		return ""
	}
	var declared struct {
		Deployment string `json:"deployment"`
	}
	_ = json.Unmarshal(metadata, &declared)
	return declared.Deployment
}

func (c Config) ServingPrincipal(model string) string {
	if c.ObservedPrincipal != "" {
		return c.ObservedPrincipal
	}
	return c.Bindings[model].PrincipalID
}

func IsServingIdentityHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Openai-Organization", "Openai-Project", "X-Goog-User-Project", "X-Goog-Request-Params", "X-Ms-Region", "X-Ms-Routing-Name":
		return true
	default:
		return false
	}
}

func (c Config) ServingIdentity(providerID, revisionID, model string) oif.ServingIdentity {
	profile, _ := c.profile()
	binding := c.Bindings[model]
	region := c.CloudRegion
	if binding.Region != "" {
		region = binding.Region
	}
	return oif.ServingIdentity{ProviderID: providerID, RevisionID: revisionID, Model: c.Model(model), ProfileID: profile.ID, ProfileRevision: profile.Revision, PrincipalID: c.ServingPrincipal(model), Snapshot: binding.Snapshot, Region: region, ResourceScope: binding.ResourceScope}
}
