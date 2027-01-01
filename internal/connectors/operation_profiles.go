package connectors

import (
	"errors"
	"fmt"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var tgiCompletionFields = strings.Fields("model prompt max_tokens temperature top_p stream seed repetition_penalty frequency_penalty stop stream_options")

func (c Config) ValidateCompletionRequest(document oif.Document) error {
	if c.ProfileID != "tgi-completions" {
		return nil
	}
	root := document.Root()
	refuse := func(field string) error {
		return &wire.RequestError{Code: "unsupported_parameter", Param: field, Message: "The TGI completion profile cannot preserve this request control."}
	}
	for _, field := range root.Members() {
		if !slices.Contains(tgiCompletionFields, field.Name) {
			return refuse(field.Name)
		}
	}
	for name, bits := range map[string]int{"max_tokens": 32, "seed": 64} {
		if value, ok := root.Lookup(name); ok && value.Kind() != oif.Null {
			if _, err := strconv.ParseUint(value.Raw(), 10, bits); err != nil {
				return refuse(name)
			}
		}
	}
	prompt, _ := root.Lookup("prompt")
	if prompt.Kind() != oif.String {
		if prompt.Kind() != oif.Array || len(prompt.Elements()) == 0 {
			return refuse("prompt")
		}
		for _, value := range prompt.Elements() {
			if value.Kind() != oif.String {
				return refuse("prompt")
			}
		}
		stream, _ := root.Lookup("stream")
		if stream.Raw() == "true" && len(prompt.Elements()) > 1 {
			return refuse("prompt")
		}
	}
	if options, ok := root.Lookup("stream_options"); ok && options.Kind() != oif.Null {
		if options.Kind() != oif.Object {
			return refuse("stream_options")
		}
		for _, option := range options.Members() {
			if option.Name != "include_usage" {
				return refuse("stream_options/" + option.Name)
			}
		}
	}
	if stop, ok := root.Lookup("stop"); ok && stop.Kind() != oif.Null {
		if stop.Kind() != oif.Array || len(stop.Elements()) > 4 {
			return refuse("stop")
		}
		for _, value := range stop.Elements() {
			if value.Kind() != oif.String {
				return refuse("stop")
			}
		}
	}
	return nil
}

const vertexLiveMethod = "google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent"

func (c Config) DuplexURL(model string) (string, error) {
	if err := c.ValidateProfile(); err != nil {
		return "", err
	}
	hosting := c.Hosting()
	if hosting != "vertex-live" && hosting != "xai-realtime" {
		return "", errors.New("provider profile does not support native duplex sessions")
	}
	base, ok := bareEndpoint(c)
	if !ok {
		return "", errors.New("native duplex endpoint must be an absolute URL without query or fragment")
	}
	socket, ok := websocketURL(base)
	if !ok {
		return "", errors.New("native duplex endpoint requires HTTP(S) hosting")
	}
	if hosting == "xai-realtime" {
		return socket + "/realtime?" + url.Values{"model": {c.Model(model)}}.Encode(), nil
	}
	if !strings.Contains(base, "/v1/projects/") {
		return socket + "/ws/" + vertexLiveMethod, nil
	}
	origin, err := url.Parse(socket)
	if err != nil {
		return "", err
	}
	return origin.Scheme + "://" + origin.Host + "/ws/" + vertexLiveMethod, nil
}

func (c Config) DuplexBoundModel(model string) (string, error) {
	if c.Hosting() != "vertex-live" {
		return c.Model(model), nil
	}
	if err := c.ValidateProfile(); err != nil {
		return "", err
	}
	if !cloudIdentifier.MatchString(c.CloudRegion) || !cloudIdentifier.MatchString(c.CloudProject) {
		return "", errors.New("Vertex Live requires a configured project and location")
	}
	bound := c.Model(model)
	prefix := vertexResource(c.CloudProject, c.CloudRegion) + hostings["vertex-google"].vertexPath + "/models/"
	if strings.HasPrefix(bound, "projects/") {
		if !strings.HasPrefix(bound, prefix) || len(bound) == len(prefix) {
			return "", errors.New("Vertex Live model must stay inside the bound project and location")
		}
		return bound, nil
	}
	if bound == "" || strings.Contains(bound, "/") {
		return "", errors.New("Vertex Live model must be a bare publisher model name")
	}
	return prefix + bound, nil
}

func (c Config) RetrievalBackend() string {
	if c.ProfileRevision != ProfileRevision {
		return ""
	}
	switch c.ProfileID {
	case "bedrock-knowledge-bases":
		if c.Kind == KindBedrock {
			return ids.RetrievalBedrock
		}
	case "vertex-rag-engine":
		if c.Kind == KindVertexAI {
			return ids.RetrievalVertex
		}
	case "azure-ai-search":
		if c.Kind == KindAzureAISearch {
			return ids.RetrievalAzure
		}
	}
	return ""
}

func (c Config) retrievalModelValid(model string) bool {
	backend := c.RetrievalBackend()
	if !ids.ValidRetrievalResource(backend, model) {
		return false
	}
	return backend != ids.RetrievalVertex || strings.HasPrefix(model, "projects/"+c.CloudProject+"/locations/"+c.CloudRegion+"/ragCorpora/")
}

func (c Config) RetrievalURL(resource string) (string, error) {
	if !c.retrievalModelValid(resource) {
		return "", errors.New("invalid bound retrieval resource")
	}
	base := strings.TrimRight(c.Endpoint, "/")
	switch c.RetrievalBackend() {
	case ids.RetrievalBedrock:
		return base + "/knowledgebases/" + url.PathEscape(resource) + "/retrieve", nil
	case ids.RetrievalVertex:
		return base + ":retrieveContexts", nil
	case ids.RetrievalAzure:
		return base + "/indexes/" + url.PathEscape(resource) + "/docs/search?api-version=" + url.QueryEscape(c.APIVersion), nil
	}
	return "", errors.New("no retrieval profile")
}

func (e Endpoints) RetrievalProbeURL(c Config, resource string) (string, error) {
	if !c.retrievalModelValid(resource) {
		return "", errors.New("invalid retrieval resource")
	}
	base := strings.TrimRight(c.Endpoint, "/")
	switch c.RetrievalBackend() {
	case ids.RetrievalBedrock:
		runtime, _ := e.bedrock(c.CloudRegion, false)
		if base != bedrockAgentRuntimeOrigin(runtime) {
			return "", errors.New("metadata certification requires the default regional Knowledge Bases endpoint")
		}
		return strings.Replace(base, "://bedrock-agent-runtime.", "://bedrock-agent.", 1) + "/knowledgebases/" + url.PathEscape(resource), nil
	case ids.RetrievalVertex:
		return base + "/ragCorpora/" + url.PathEscape(resource[strings.LastIndex(resource, "/")+1:]), nil
	case ids.RetrievalAzure:
		return base + "/indexes/" + url.PathEscape(resource) + "?api-version=" + url.QueryEscape(c.APIVersion), nil
	}
	return "", errors.New("no retrieval profile")
}

func (c Config) OperationURL(d operations.Dialect, model string) (string, error) {
	p, err := c.profile()
	if err != nil {
		return "", err
	}
	target, ok := registry.Lookup(p.OperationDialect(d.Operation.ID))
	if !ok || target.Identity != d.Identity {
		return "", errors.New("operation dialect differs from provider profile")
	}
	if err := c.ValidateProfile(); err != nil {
		return "", err
	}
	if d.Address.RelativePath != "" {
		path := d.Address.RelativePath
		if c.Hosting() != "direct-compatible" || strings.ContainsAny(path, "?#\\") || strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
			return "", errors.New("invalid registered operation path")
		}
		if strings.Contains(path, "{model}") {
			model = c.Model(model)
			if !validPathModel(model) || strings.Count(path, "{model}") != 1 {
				return "", errors.New("invalid registered operation path")
			}
			path = strings.Replace(path, "{model}", url.PathEscape(model), 1)
		} else if strings.ContainsAny(path, "{}") {
			return "", errors.New("invalid registered operation path")
		}
		base, err := url.Parse(profileBase(c))
		if err != nil {
			return "", err
		}
		base.Path = strings.TrimRight(base.Path, "/") + "/" + path
		return base.String(), nil
	}
	paths := map[string]wire.Format{"decisions": wire.Decisions, "gemini_decisions": wire.GeminiDecisions, "systemone": wire.SystemOne, "embeddings": wire.Embeddings, "moderation": wire.Moderation, "input_tokens": wire.InputTokens, "anthropic_count": wire.AnthropicCount, "gemini_count": wire.GeminiCount, "bedrock_count": wire.BedrockCount, "gemini_embeddings": wire.GeminiEmbeddings, "gemini_embeddings_batch": wire.GeminiEmbeddingsBatch, "vertex_embeddings": wire.VertexEmbeddings, "bedrock_embeddings": wire.BedrockEmbeddings, "rerank": wire.Rerank, "documentai_process": wire.DocumentAIProcess}
	encodedWire, ok := paths[d.Address.FamilyPath]
	if !ok {
		return "", errors.New("operation path adapter is not registered")
	}
	return (Endpoints{}).URL(c, encodedWire, model, false)
}

func validPathModel(model string) bool {
	if model == "" || len(model) > 128 || model == "." || model == ".." {
		return false
	}
	for _, r := range model {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '~' || r == '-') {
			return false
		}
	}
	return true
}

func (c Config) DeclaresSemanticHeader(name string) bool {
	p, err := c.profile()
	return err == nil && slices.ContainsFunc(p.SemanticHeaders, func(declared string) bool { return strings.EqualFold(declared, name) })
}

func (c Config) SemanticHeader(name string) (string, bool) {
	for published, value := range c.SemanticHeaders {
		if strings.EqualFold(published, name) {
			return value, true
		}
	}
	return "", false
}

func (c Config) WithSemanticHeader(name, value string) Config {
	published := make(map[string]string, len(c.SemanticHeaders)+1)
	for existing, v := range c.SemanticHeaders {
		if !strings.EqualFold(existing, name) {
			published[existing] = v
		}
	}
	published[textproto.CanonicalMIMEHeaderKey(name)] = value
	c.SemanticHeaders = published
	if c.compiled != nil {
		if c.compiled.headerErr == nil {
			if err := validateSingleSemanticHeader(name, value, len(published), c.compiled.credentialHeaders); err != nil {
				updated := *c.compiled
				updated.headerErr = err
				c.compiled = &updated
			}
		} else {
			updated := *c.compiled
			updated.headerErr = c.validateSemanticHeaders(c.compiled.profile)
			c.compiled = &updated
		}
	}
	return c
}

func (c Config) ApplySemantic(req *http.Request) error {
	if err := c.ValidateProfile(); err != nil {
		return err
	}
	p, _ := c.profile()
	if p.Hosting == "direct-anthropic" {
		req.Header.Set("Anthropic-Version", p.DialectRevision)
	}
	for name, value := range c.SemanticHeaders {
		if p.Hosting == "bedrock-anthropic-invoke" && strings.EqualFold(name, "Anthropic-Beta") {
			continue
		}
		req.Header.Set(name, value)
	}
	if len(c.QuerySettings) > 0 {
		query := req.URL.Query()
		for name, value := range c.QuerySettings {
			if existing, found := query[name]; found && (len(existing) != 1 || existing[0] != value) {
				return fmt.Errorf("query setting %s collides with operation addressing", name)
			}
			query.Set(name, value)
		}
		req.URL.RawQuery = query.Encode()
	}
	return nil
}

func (p Profile) BindIngressSemanticHeader(name, value string) (bool, error) {
	if !strings.EqualFold(name, "Anthropic-Version") || !envelopsMessages(p.Hosting) {
		return false, nil
	}
	if value != anthropicMessagesRevision {
		return true, errors.New("the ingress API revision has no qualified hosting binding")
	}
	return true, nil
}

func (c Config) TakesAnthropicBeta() bool {
	return c.DeclaresSemanticHeader("Anthropic-Beta")
}
