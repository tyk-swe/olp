package connectors

import (
	"encoding/json"
	"errors"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"regexp"
	"slices"
	"strings"
)

type hostingTraits struct {
	baseSuffix        string
	deployment        bool
	apiVersion        bool
	resourceResponses bool
	azureScope        string
	awsService        string
	eventStream       bool
	awsBearer         bool
	model             *regexp.Regexp
	googleService     string
	vertexPath        string
	messages          upstreamPath
}

const (
	cognitiveServicesScope = "https://cognitiveservices.azure.com/.default"
)

var hostings = map[string]hostingTraits{
	"azure-ai-search":          {azureScope: "https://search.azure.com/.default"},
	"vertex-rag-engine":        {googleService: vertexAI},
	"google-document-ai":       {googleService: documentAI},
	"bedrock-knowledge-bases":  {awsService: "bedrock"},
	"azure-deployment":         {deployment: true, apiVersion: true, azureScope: cognitiveServicesScope},
	"azure-responses-legacy":   {deployment: true, apiVersion: true, resourceResponses: true, azureScope: cognitiveServicesScope},
	"azure-v1":                 {baseSuffix: "/openai/v1", azureScope: "https://ai.azure.com/.default"},
	"bedrock-converse":         {awsService: "bedrock", eventStream: true},
	"bedrock-anthropic-invoke": {awsService: "bedrock", eventStream: true, messages: bedrockInvokePath},
	"bedrock-invoke":           {awsService: "bedrock"},
	"bedrock-batch-inference":  {awsService: "bedrock"},
	"bedrock-nova-sonic":       {awsService: "bedrock", eventStream: true},
	"sagemaker-openai":         {awsService: "sagemaker", awsBearer: true},
	"vertex-google":            {googleService: vertexAI, vertexPath: "/publishers/google"},
	"vertex-anthropic": {googleService: vertexAI, vertexPath: "/publishers/anthropic",
		messages: upstreamPath{unary: "/models/{model}:rawPredict", streaming: "/models/{model}:streamRawPredict"}},
	"vertex-openai": {googleService: vertexAI, vertexPath: "/endpoints/openapi",
		model: regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[A-Za-z0-9][A-Za-z0-9._@:-]{0,127}$`)},
}

func envelopsMessages(hosting string) bool {
	return hostings[hosting].messages != upstreamPath{}
}

func (c Config) EnvelopsMessages() bool { return envelopsMessages(c.Hosting()) }

func (c Config) traits() hostingTraits {
	return hostings[c.Hosting()]
}

func (c Config) ValidModel(model string) bool {
	if c.RetrievalBackend() != "" {
		return c.retrievalModelValid(model)
	}
	if syntax := c.traits().model; syntax != nil {
		return syntax.MatchString(model) && !strings.Contains(model, "..")
	}
	return ModelValid(c.Kind, model)
}

func (c Config) UsesAWSBearer() bool { return c.traits().awsBearer }

func (c Config) AzureScope() string {
	if scope := c.traits().azureScope; scope != "" {
		return scope
	}
	return cognitiveServicesScope
}

func (c Config) AWSService() string {
	if c.SigningService != "" {
		return c.SigningService
	}
	if service := c.traits().awsService; service != "" {
		return service
	}
	return "bedrock"
}

func NormalizeTuningDatasetPrefixes(kind Kind, prefixes []string) ([]string, error) {
	return normalizeVertexPrefixes(kind, prefixes, "dataset")
}

func NormalizeDocumentURIPrefixes(kind Kind, prefixes []string) ([]string, error) {
	return normalizeVertexPrefixes(kind, prefixes, "document")
}

func normalizeVertexPrefixes(kind Kind, prefixes []string, subject string) ([]string, error) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	if kind != KindVertexAI || len(prefixes) > 32 {
		return nil, errors.New("use at most 32 " + subject + " URI prefixes on a Vertex connection")
	}
	normalized := make([]string, len(prefixes))
	for i, prefix := range prefixes {
		var err error
		if normalized[i], err = normalizeBatchStoragePrefix(prefix, "gs"); err != nil {
			return nil, err
		}
	}
	slices.Sort(normalized)
	return slices.Compact(normalized), nil
}

func (c Config) AllowsTuningDataset(uri string) bool {
	return underAnyPrefix(c.TuningDatasetURIPrefixes, uri)
}

func (c Config) AllowsDocumentURI(uri string) bool {
	return underAnyPrefix(c.DocumentURIPrefixes, uri)
}

func underAnyPrefix(prefixes []string, uri string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool { return (BatchStorage{}).Contains(prefix, uri) })
}

var ErrAuthentication = errors.New("provider authentication failed")

var ErrCredentialRejected error = rejected{}

type rejected struct{}

func (rejected) Error() string        { return ErrAuthentication.Error() }
func (rejected) Is(target error) bool { return target == ErrAuthentication }

type AuthMode string

const (
	AuthNone              AuthMode = "none"
	AuthAPIKey            AuthMode = "api_key"
	AuthHeaders           AuthMode = "headers"
	AuthADC               AuthMode = "adc"
	AuthServiceAccount    AuthMode = "service_account"
	AuthAzureDefault      AuthMode = "azure_default"
	AuthAzureClientSecret AuthMode = "azure_client_secret"
	AuthDefaultChain      AuthMode = "default_chain"
	AuthStatic            AuthMode = "static"
	AuthIBMIAM            AuthMode = "ibm_iam"
	AuthStaticCredential  AuthMode = "static_credential"
	AuthGrant             AuthMode = "grant"
)

func SecretRequired(mode AuthMode) bool {
	switch mode {
	case AuthNone, AuthADC, AuthAzureDefault, AuthDefaultChain:
		return false
	default:
		return true
	}
}

func ValidateCredentialSource(source string, kind Kind, mode AuthMode) error {
	switch source {
	case "", "operator":
		return nil
	case "caller":
		if kind != KindPlugin && (mode == AuthAPIKey || mode == AuthHeaders || mode == AuthStatic) {
			return nil
		}
		return errors.New("Caller credentials require API-key, declared-header, or static AWS authentication on a built-in connector.")
	default:
		return errors.New("Choose operator or caller credentials.")
	}
}

func defaultSchema(profileID, dialect, operation string) json.RawMessage {
	codec, registered := registry.Lookup(dialect)
	fields := map[string]any{}
	for _, name := range defaultFields(dialect, operation) {
		if profileID == "tgi-completions" && !slices.Contains(tgiCompletionFields, name) {
			continue
		}
		fields[name] = defaultControlSchema(dialect, operation, name)
		if field, found := codec.Defaults[name]; registered && found {
			fields[name] = field.Schema
		}
	}
	schema, _ := json.Marshal(map[string]any{"type": "object", "additionalProperties": false, "required": []string{"dialect"}, "properties": map[string]any{
		"dialect": map[string]any{"const": dialect}, "values": map[string]any{"type": "object", "additionalProperties": false, "properties": fields}, "native_options": map[string]any{"type": "object", "description": "Operation payload extensions; routing, credentials and resource references are reserved."},
	}})
	return schema
}

func defaultControlSchema(dialect, operation, name string) map[string]any {
	kind := defaultControlKind(operation, name)
	schema := map[string]any{"title": name, "type": []string{kind, "null"}}
	if operation == "translation" {
		if name == "response_format" {
			schema["enum"] = slices.Collect(func(yield func(any) bool) {
				for _, format := range wire.TranslationResponseFormats() {
					if !yield(format) {
						return
					}
				}
				yield(nil)
			})
		}
		if name == "temperature" {
			schema["minimum"], schema["maximum"] = 0, 1
		}
	}
	if kind == "array" || kind == "object" {
		schema["description"] = "Replaced atomically; never recursively merged."
	}
	if kind == "integer" {
		schema["minimum"] = 1
	}
	if operation == "image_generation" && name == "output_compression" {
		schema["type"] = []string{"integer", "null"}
	}
	if dialect == "openai-completions" {
		switch name {
		case "logprobs":
			schema["type"], schema["minimum"], schema["maximum"] = []string{"integer", "null"}, 0, 5
		case "best_of":
			schema["type"], schema["minimum"] = []string{"integer", "null"}, 1
		case "seed":
			schema["type"] = []string{"integer", "null"}
		case "max_tokens":
			schema["minimum"] = 0
		case "echo":
			schema["type"] = []string{"boolean", "null"}
		case "logit_bias":
			schema["type"] = []string{"object", "null"}
		case "stop":
			schema["type"] = []string{"string", "array", "null"}
			schema["items"] = map[string]any{"type": "string"}
		}
	}
	return schema
}
