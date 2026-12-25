package connectors

import (
	"errors"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/network"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"golang.org/x/net/http/httpguts"
)

func (c Config) ValidateProfile() error {
	if c.compiled != nil {
		return c.compiled.headerErr
	}
	_, err := c.validateProfileUncached()
	return err
}

func (c Config) validateProfileUncached() (Profile, error) {
	if c.Plugin == nil && len(c.PluginOptions) > 0 {
		return Profile{}, errors.New("only plugin profiles declare options")
	}
	p, err := c.profile()
	if err != nil {
		return Profile{}, err
	}
	if c.Plugin != nil {
		if err = c.Plugin.ValidateOptions(c.PluginOptions); err != nil {
			return Profile{}, err
		}
	}
	if p.Kind != c.Kind || !slices.Contains(p.Authentication, c.AuthMode) {
		return Profile{}, errors.New("profile, connector kind and authentication are not a supported composition")
	}
	for _, check := range []func(Profile) error{
		c.validateProfileDefaultsAllowed,
		c.validateProfileVendor,
		c.validateSemanticHeaders,
		c.validateQuerySettings,
		c.validateCredentialHeaderConflicts,
		c.validateDefaultsAndBindings,
	} {
		if err := check(p); err != nil {
			return Profile{}, err
		}
	}
	return p, nil
}

func (c Config) validateProfileDefaultsAllowed(p Profile) error {
	if c.RetrievalBackend() != "" && (len(c.OperationDefaults) > 0 || len(c.Bindings) > 0) {
		return errors.New("retrieval profiles take resource and filter configuration from their explicit retrieval bindings")
	}
	switch p.Dialect {
	case "gemini-interactions", "gemini-live", "gemini-agents":
		return c.forbidProfileDefaults(
			"Gemini lifecycle profile does not admit unimplemented provider defaults",
			"Gemini lifecycle profile does not admit unimplemented model defaults",
		)
	case "xai-realtime", "vertex-realtime", "bedrock-realtime":
		return c.forbidProfileDefaults(
			"native duplex profile does not admit provider defaults on opaque frames",
			"native duplex profile does not admit model defaults on opaque frames",
		)
	}
	return nil
}

func (c Config) forbidProfileDefaults(providerMessage, modelMessage string) error {
	if len(c.OperationDefaults) > 0 {
		return errors.New(providerMessage)
	}
	for _, binding := range c.Bindings {
		if len(binding.Defaults) > 0 {
			return errors.New(modelMessage)
		}
	}
	return nil
}

func (c Config) validateProfileVendor(p Profile) error {
	if required, pinned := p.reviewedVendor(); pinned && c.VendorID != required {
		return errors.New(p.vendorFamily() + " profile requires its reviewed vendor")
	}
	if _, generation := generationFamily(p.Dialect); generation {
		if contract, ok := vendors.Lookup(c.VendorID); ok && len(contract.Dialects) > 0 && !contract.Speaks(p.Dialect) {
			return errors.New("the vendor's reviewed contract does not include the profile's dialect")
		}
	}
	return nil
}

func (c Config) validateSemanticHeaders(_ Profile) error {
	if len(c.SemanticHeaders) > 16 || len(c.QuerySettings) > 16 {
		return errors.New("use at most 16 semantic headers and query settings")
	}
	seen := make(map[string]bool, len(c.SemanticHeaders))
	for name, value := range c.SemanticHeaders {
		key := textproto.CanonicalMIMEHeaderKey(name)
		if seen[key] || !ConfigurableHeader(name) || len(value) > 2048 || !httpguts.ValidHeaderFieldValue(value) {
			return errors.New("semantic header is duplicated, malformed or reserved")
		}
		seen[key] = true
		if slices.ContainsFunc(c.CredentialHeaders, func(h string) bool { return strings.EqualFold(h, key) }) {
			return errors.New("semantic headers cannot also be credential headers")
		}
	}
	return nil
}

func validateSingleSemanticHeader(name, value string, total int, credentialHeaders map[string]struct{}) error {
	if total > 16 {
		return errors.New("use at most 16 semantic headers and query settings")
	}
	key := textproto.CanonicalMIMEHeaderKey(name)
	if !ConfigurableHeader(name) || len(value) > 2048 || !httpguts.ValidHeaderFieldValue(value) {
		return errors.New("semantic header is duplicated, malformed or reserved")
	}
	if _, conflict := credentialHeaders[key]; conflict {
		return errors.New("semantic headers cannot also be credential headers")
	}
	return nil
}

func (c Config) validateQuerySettings(_ Profile) error {
	for name, value := range c.QuerySettings {
		if name == "" || len(name) > 2048 || len(value) > 2048 || strings.ContainsAny(name, "\r\n\x00") || strings.ContainsAny(value, "\r\n\x00") {
			return errors.New("query setting is malformed or too long")
		}
	}
	return nil
}

func (c Config) validateCredentialHeaderConflicts(p Profile) error {
	for _, h := range c.CredentialHeaders {
		if slices.ContainsFunc(p.SemanticHeaders, func(v string) bool { return strings.EqualFold(v, h) }) {
			return errors.New("semantic/version headers belong in semantic_headers independently of credentials")
		}
	}
	return nil
}

func validateProfileEndpoint(c Config, u *url.URL) error {
	switch c.Hosting() {
	case pluginHosting:
		address, err := url.Parse(c.Plugin.Address(c.PluginOptions))
		if err != nil || Origin(u) != Origin(address) {
			return errors.New("a plugin endpoint must use its profile's origin")
		}
	case "azure-v1":
		if c.APIVersion != "" || c.CloudProject != "" || c.CloudRegion != "" {
			return errors.New("Azure v1 does not use a dated api_version, project or region field")
		}
		if c.Deployment != "" && !ModelValid(c.Kind, c.Deployment) {
			return errors.New("Azure deployment is malformed")
		}
	case "azure-responses-legacy":
		if c.CloudProject != "" || c.CloudRegion != "" {
			return errors.New("legacy Azure Responses does not use project or region fields")
		}
		if _, err := time.Parse("2006-01-02", strings.TrimSuffix(c.APIVersion, "-preview")); err != nil {
			return errors.New("legacy Azure Responses requires a dated API version")
		}
	}
	return nil
}

type EndpointPolicy interface {
	ValidateConnection(*network.Options) error
	ValidateEndpoint(string) (*url.URL, error)
}

func (c Config) Validate(policy EndpointPolicy) error {
	if err := policy.ValidateConnection(c.Network); err != nil {
		return err
	}
	if err := c.ValidateProfile(); err != nil {
		return err
	}
	u, err := policy.ValidateEndpoint(c.Endpoint)
	if err != nil {
		return err
	}
	if c.Kind == KindVertexAI && !c.VertexDestination(u) {
		return errors.New("Vertex credentials require a secure configured endpoint")
	}
	if err := validateProfileEndpoint(c, u); err != nil {
		return err
	}
	if hosting := c.Hosting(); hosting == "azure-v1" || hosting == "azure-responses-legacy" {
		return nil
	}
	if validateKind, ok := kindValidators[c.Kind]; ok {
		return validateKind(c, u)
	}
	return validateNoCloudContext(c)
}

var kindValidators = map[Kind]func(Config, *url.URL) error{
	KindAzureAISearch: validateAzureAISearch,
	KindAzureOpenAI:   validateAzureOpenAI,
	KindVertexAI:      validateVertexAI,
	KindSageMaker:     validateSageMaker,
	KindWatsonx:       validateWatsonx,
	KindBedrock:       validateBedrock,
}

func validateAzureAISearch(c Config, u *url.URL) error {
	if u.Path != "" || c.CloudRegion != "" || c.CloudProject != "" || c.Deployment != "" || strings.TrimSpace(c.APIVersion) == "" {
		return errors.New("Azure AI Search requires its dedicated profile, a service origin and an api_version")
	}
	return nil
}

func validateAzureOpenAI(c Config, _ *url.URL) error {
	if !ModelValid(c.Kind, c.Deployment) {
		return errors.New("Azure deployment must be a valid deployment identifier")
	}
	version := strings.TrimSuffix(c.APIVersion, "-preview")
	date, err := time.Parse("2006-01-02", version)
	if err != nil || date.Year() < 2020 {
		return errors.New("Azure api_version must be a valid YYYY-MM-DD or YYYY-MM-DD-preview")
	}
	if c.CloudRegion != "" || c.CloudProject != "" {
		return errors.New("Azure uses endpoint, deployment and API version")
	}
	return nil
}

func validateVertexAI(c Config, _ *url.URL) error {
	if !cloudIdentifier.MatchString(c.CloudRegion) || !cloudIdentifier.MatchString(c.CloudProject) {
		return errors.New("Vertex requires a project and location")
	}
	if c.Deployment != "" || c.APIVersion != "" {
		return errors.New("Vertex deployment and API version belong in the native endpoint")
	}
	return nil
}

func validateSageMaker(c Config, _ *url.URL) error {
	if !cloudIdentifier.MatchString(c.CloudRegion) {
		return errors.New("SageMaker requires an AWS region")
	}
	if c.CloudProject != "" || c.Deployment != "" || c.APIVersion != "" {
		return errors.New("SageMaker uses a runtime endpoint and region")
	}
	return nil
}

func validateWatsonx(c Config, _ *url.URL) error {
	if !cloudIdentifier.MatchString(c.CloudRegion) || !cloudIdentifier.MatchString(c.CloudProject) {
		return errors.New("watsonx requires a region and a project ID")
	}
	if c.Deployment != "" {
		return errors.New("watsonx uses a regional endpoint, region and project")
	}
	if date, err := time.Parse(time.DateOnly, c.APIVersion); c.APIVersion != "" && (err != nil || date.Year() < 2024) {
		return errors.New("watsonx api_version must be a YYYY-MM-DD date")
	}
	return nil
}

func validateBedrock(c Config, _ *url.URL) error {
	if !cloudIdentifier.MatchString(c.CloudRegion) {
		return errors.New("Bedrock requires an AWS region")
	}
	if c.CloudProject != "" || c.Deployment != "" || c.APIVersion != "" {
		return errors.New("Bedrock uses endpoint and region")
	}
	return nil
}

func validateNoCloudContext(c Config) error {
	if c.CloudRegion != "" || c.CloudProject != "" || c.Deployment != "" || c.APIVersion != "" {
		return errors.New("Cloud context applies only to cloud connectors")
	}
	return nil
}
