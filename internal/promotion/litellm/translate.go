package litellm

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/oapi-codegen/nullable"
	"go.yaml.in/yaml/v3"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	defaultOverallTimeoutMS = 60000
	defaultTargetTimeoutMS  = 30000
	minTimeoutMS            = 1000
	maxTimeoutMS            = 600000
	maxRetries              = 10
	defaultBaseBackoffMS    = 250
	defaultMaxBackoffMS     = 5000
	maxBackoffMS            = 60000
	maxFallbacks            = 4
	defaultAzureAPIVersion  = "2024-10-21"
	defaultBedrockRegion    = "us-east-1"
	defaultVertexLocation   = "us-central1"
)

// Result holds the translated secret-free OpenLLMProxy configuration document,
// required credential slots, and structured warnings for unsupported directives.
type Result struct {
	Document            contract.ConfigurationDocument
	RequiredCredentials []contract.LiteLLMCredentialSlot
	Warnings            []contract.LiteLLMImportWarning
}

// Translate parses a LiteLLM config.yaml document and maps supported model_list
// and router_settings entries into a secret-free OpenLLMProxy ConfigurationDocument.
func Translate(rawYAML string) (Result, error) {
	if strings.TrimSpace(rawYAML) == "" {
		return Result{}, problem.Invalid("yaml", "Send a LiteLLM config.yaml document.")
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(rawYAML), &doc); err != nil {
		return Result{}, problem.Invalid("yaml", err.Error())
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return Result{}, problem.Invalid("yaml", "LiteLLM configuration must be a YAML mapping.")
	}

	t := &translator{
		providerByKey: make(map[providerKey]*providerBuilder),
		usedProviders: make(map[string]int),
		routeByName:   make(map[string]*routeBuilder),
		slugByName:    make(map[string]string),
		usedSlugs:     make(map[string]struct{}),
	}

	root := doc.Content[0]
	var modelListNode *yaml.Node
	var routerSettingsNode *yaml.Node

	for i := 0; i+1 < len(root.Content); i += 2 {
		keyNode := root.Content[i]
		valNode := root.Content[i+1]
		key := keyNode.Value
		switch key {
		case "model_list":
			modelListNode = valNode
		case "router_settings":
			routerSettingsNode = valNode
		case "general_settings":
			t.warnUnsupportedMapping("general_settings", valNode)
		case "litellm_settings":
			t.warnUnsupportedMapping("litellm_settings", valNode)
		default:
			t.warnUnsupportedNode(key, valNode)
		}
	}

	var router routerConfig
	if routerSettingsNode != nil {
		var err error
		router, err = t.parseRouterSettings(routerSettingsNode)
		if err != nil {
			return Result{}, err
		}
	}

	if modelListNode == nil {
		return Result{}, problem.Invalid("model_list", "Declare at least one entry in model_list.")
	}
	if err := t.parseModelList(modelListNode, router); err != nil {
		return Result{}, err
	}

	t.applyFallbacks(router)

	return t.build(), nil
}

type translator struct {
	providers     []*providerBuilder
	providerByKey map[providerKey]*providerBuilder
	usedProviders map[string]int

	routes      []*routeBuilder
	routeByName map[string]*routeBuilder
	slugByName  map[string]string
	usedSlugs   map[string]struct{}

	warnings []contract.LiteLLMImportWarning
}

type providerKey struct {
	kind         connectors.Kind
	authMode     connectors.AuthMode
	endpoint     string
	cloudRegion  string
	cloudProject string
	deployment   string
	apiVersion   string
	credIdentity string
}

type providerBuilder struct {
	name                 string
	kind                 connectors.Kind
	authMode             connectors.AuthMode
	endpoint             string
	cloudRegion          string
	cloudProject         string
	deployment           string
	apiVersion           string
	sourceEnv            string
	inlineSecretStripped bool
	models               map[string]contract.ConfigurationModelEntry
}

type routeBuilder struct {
	modelName        string
	slug             string
	operations       []string
	overallTimeoutMS int32
	maxAttempts      int32
	retry            *contract.RouteRetry
	targets          []contract.ConfigurationRouteTarget
	fallbacks        []contract.RouteFallback
}

type routerConfig struct {
	timeoutMS              int32
	hasTimeout             bool
	numRetries             int
	retryAfterMS           int64
	hasRetryAfter          bool
	fallbacks              []fallbackRule
	contextWindowFallbacks []fallbackRule
	contentPolicyFallbacks []fallbackRule
}

type fallbackRule struct {
	source  string
	targets []string
	path    string
}

type secretSpec struct {
	present bool
	envName string
	inline  bool
	field   string
}

func (t *translator) warn(path, code, message string) {
	t.warnings = append(t.warnings, contract.LiteLLMImportWarning{
		Path:    path,
		Code:    code,
		Message: message,
	})
}

func (t *translator) warnUnsupportedKey(path string) {
	msg := path + " is not imported by OpenLLMProxy."
	if path == "general_settings.master_key" {
		msg = "general_settings.master_key is not imported; configure API keys in OpenLLMProxy."
	}
	t.warn(path, "unsupported_key", msg)
}

func (t *translator) warnUnsupportedMapping(prefix string, node *yaml.Node) {
	if node == nil || node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return
	}
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		t.warnUnsupportedKey(prefix)
		return
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		childKey := node.Content[i].Value
		childPath := prefix + "." + childKey
		t.warnUnsupportedKey(childPath)
	}
}

func (t *translator) warnUnsupportedNode(prefix string, node *yaml.Node) {
	if node == nil || node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return
	}
	if node.Kind == yaml.MappingNode && len(node.Content) > 0 {
		t.warnUnsupportedMapping(prefix, node)
		return
	}
	t.warnUnsupportedKey(prefix)
}

func (t *translator) parseRouterSettings(node *yaml.Node) (routerConfig, error) {
	var cfg routerConfig
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return cfg, nil
	}
	if node.Kind != yaml.MappingNode {
		return cfg, problem.Invalid("router_settings", "router_settings must be a YAML mapping.")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		val := node.Content[i+1]
		path := "router_settings." + key
		switch key {
		case "timeout":
			secs, ok := parseFloat(val)
			if !ok || secs <= 0 {
				return cfg, problem.Invalid(path, "router_settings.timeout must be a positive number of seconds.")
			}
			cfg.timeoutMS = clampTimeoutMS(secs)
			cfg.hasTimeout = true
		case "num_retries":
			retries, ok := parseInt(val)
			if !ok || retries < 0 {
				return cfg, problem.Invalid(path, "router_settings.num_retries must be a non-negative integer.")
			}
			if retries > maxRetries {
				t.warn(path, "value_clamped", fmt.Sprintf("%s was clamped to OpenLLMProxy maximum of %d retries.", path, maxRetries))
				retries = maxRetries
			}
			cfg.numRetries = retries
		case "retry_after":
			secs, ok := parseFloat(val)
			if !ok || secs < 0 {
				return cfg, problem.Invalid(path, "router_settings.retry_after must be a non-negative number of seconds.")
			}
			if secs > 0 {
				ms := int64(math.Round(secs * 1000))
				if ms < 1 {
					ms = 1
				}
				if ms > maxBackoffMS {
					ms = maxBackoffMS
				}
				cfg.retryAfterMS = ms
				cfg.hasRetryAfter = true
			}
		case "fallbacks":
			rules, err := parseFallbackList(path, val)
			if err != nil {
				return cfg, err
			}
			cfg.fallbacks = rules
		case "context_window_fallbacks":
			rules, err := parseFallbackList(path, val)
			if err != nil {
				return cfg, err
			}
			cfg.contextWindowFallbacks = rules
		case "content_policy_fallbacks":
			rules, err := parseFallbackList(path, val)
			if err != nil {
				return cfg, err
			}
			cfg.contentPolicyFallbacks = rules
		default:
			t.warnUnsupportedKey(path)
		}
	}
	return cfg, nil
}

func parseFallbackList(path string, node *yaml.Node) ([]fallbackRule, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, problem.Invalid(path, path+" must be a list of fallback mappings.")
	}
	var rules []fallbackRule
	for idx, item := range node.Content {
		itemPath := fmt.Sprintf("%s[%d]", path, idx)
		if item.Kind != yaml.MappingNode {
			return nil, problem.Invalid(itemPath, itemPath+" must be a mapping from source model_name to fallback list.")
		}
		for j := 0; j+1 < len(item.Content); j += 2 {
			source := strings.TrimSpace(item.Content[j].Value)
			targetsNode := item.Content[j+1]
			if targetsNode.Kind != yaml.SequenceNode {
				return nil, problem.Invalid(itemPath+"."+source, "Fallback targets must be a list of model names.")
			}
			var targets []string
			for _, tn := range targetsNode.Content {
				if tn.Kind != yaml.ScalarNode || strings.TrimSpace(tn.Value) == "" {
					return nil, problem.Invalid(itemPath+"."+source, "Fallback targets must be non-empty strings.")
				}
				targets = append(targets, strings.TrimSpace(tn.Value))
			}
			rules = append(rules, fallbackRule{source: source, targets: targets, path: itemPath})
		}
	}
	return rules, nil
}

func (t *translator) parseModelList(node *yaml.Node, router routerConfig) error {
	if node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
		return problem.Invalid("model_list", "model_list must be a non-empty YAML sequence.")
	}
	for idx, item := range node.Content {
		entryPath := fmt.Sprintf("model_list[%d]", idx)
		if item.Kind != yaml.MappingNode {
			return problem.Invalid(entryPath, entryPath+" must be a YAML mapping.")
		}
		if err := t.parseModelEntry(entryPath, item, router); err != nil {
			return err
		}
	}
	return nil
}

func (t *translator) parseModelEntry(entryPath string, node *yaml.Node, router routerConfig) error {
	var modelName string
	var paramsNode *yaml.Node
	var infoNode *yaml.Node

	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		val := node.Content[i+1]
		switch key {
		case "model_name":
			if val.Kind != yaml.ScalarNode {
				return problem.Invalid(entryPath+".model_name", "model_name must be a string.")
			}
			modelName = strings.TrimSpace(val.Value)
		case "litellm_params":
			paramsNode = val
		case "model_info":
			infoNode = val
		default:
			t.warnUnsupportedKey(entryPath + "." + key)
		}
	}

	if modelName == "" {
		return problem.Invalid(entryPath+".model_name", "Each model_list entry requires a non-empty model_name.")
	}
	if paramsNode == nil || paramsNode.Kind != yaml.MappingNode {
		return problem.Invalid(entryPath+".litellm_params", "Each model_list entry requires a litellm_params mapping.")
	}

	operation := "generation"
	if infoNode != nil && !(infoNode.Kind == yaml.ScalarNode && infoNode.Tag == "!!null") {
		if infoNode.Kind != yaml.MappingNode {
			t.warnUnsupportedKey(entryPath + ".model_info")
		} else {
			for i := 0; i+1 < len(infoNode.Content); i += 2 {
				k := infoNode.Content[i].Value
				v := infoNode.Content[i+1]
				if k == "mode" && v.Kind == yaml.ScalarNode {
					switch strings.ToLower(strings.TrimSpace(v.Value)) {
					case "embedding", "embeddings":
						operation = "embeddings"
					case "chat", "completion", "responses", "":
						operation = "generation"
					default:
						t.warnUnsupportedKey(entryPath + ".model_info.mode")
					}
				} else {
					t.warnUnsupportedKey(entryPath + ".model_info." + k)
				}
			}
		}
	}

	var (
		rawModel        string
		apiBase         string
		apiVersion      string
		customProvider  string
		awsRegion       string
		vertexProject   string
		vertexLocation  string
		secret          secretSpec
		entryTimeoutMS  int32
		hasEntryTimeout bool
		weight          int32 = 1
		priority        int32
	)

	paramsPath := entryPath + ".litellm_params"
	for i := 0; i+1 < len(paramsNode.Content); i += 2 {
		key := paramsNode.Content[i].Value
		val := paramsNode.Content[i+1]
		path := paramsPath + "." + key
		switch key {
		case "model":
			if val.Kind != yaml.ScalarNode {
				return problem.Invalid(path, "litellm_params.model must be a string.")
			}
			rawModel = strings.TrimSpace(val.Value)
		case "api_key":
			if val.Kind == yaml.ScalarNode && val.Tag != "!!null" {
				secret = mergeSecret(secret, parseSecret(val.Value, key))
			}
		case "aws_access_key_id", "aws_secret_access_key", "vertex_credentials":
			if val.Kind == yaml.ScalarNode && val.Tag != "!!null" {
				secret = mergeSecret(secret, parseSecret(val.Value, key))
			}
		case "api_base":
			if val.Kind != yaml.ScalarNode {
				return problem.Invalid(path, "litellm_params.api_base must be a string.")
			}
			if val.Tag != "!!null" {
				apiBase = strings.TrimSpace(val.Value)
			}
		case "api_version":
			if val.Kind == yaml.ScalarNode && val.Tag != "!!null" {
				apiVersion = strings.TrimSpace(val.Value)
			}
		case "custom_llm_provider":
			if val.Kind == yaml.ScalarNode && val.Tag != "!!null" {
				customProvider = strings.ToLower(strings.TrimSpace(val.Value))
			}
		case "aws_region_name":
			if val.Kind == yaml.ScalarNode && val.Tag != "!!null" {
				awsRegion = strings.TrimSpace(val.Value)
			}
		case "vertex_project":
			if val.Kind == yaml.ScalarNode && val.Tag != "!!null" {
				vertexProject = strings.TrimSpace(val.Value)
			}
		case "vertex_location":
			if val.Kind == yaml.ScalarNode && val.Tag != "!!null" {
				vertexLocation = strings.TrimSpace(val.Value)
			}
		case "timeout":
			secs, ok := parseFloat(val)
			if !ok || secs <= 0 {
				return problem.Invalid(path, "litellm_params.timeout must be a positive number of seconds.")
			}
			entryTimeoutMS = clampTimeoutMS(secs)
			hasEntryTimeout = true
		case "weight":
			w, ok := parseInt(val)
			if !ok || w < 1 || w > 1000000 {
				return problem.Invalid(path, "litellm_params.weight must be an integer between 1 and 1000000.")
			}
			weight = int32(w)
		case "order":
			p, ok := parseInt(val)
			if !ok || p < 0 || p > 32767 {
				return problem.Invalid(path, "litellm_params.order must be an integer between 0 and 32767.")
			}
			priority = int32(p)
		default:
			t.warnUnsupportedKey(path)
		}
	}

	if rawModel == "" {
		return problem.Invalid(paramsPath+".model", "Each model_list entry requires litellm_params.model.")
	}

	resolved, err := t.resolveProvider(paramsPath, rawModel, customProvider, apiBase, apiVersion, awsRegion, vertexProject, vertexLocation, secret)
	if err != nil {
		return err
	}

	provider := t.ensureProvider(resolved, secret)
	if secret.inline && connectors.SecretRequired(provider.authMode) {
		t.warn(
			paramsPath+"."+secret.field,
			"inline_secret_stripped",
			fmt.Sprintf("Inline secret in %s.%s was stripped; bind credential %s/primary during plan or apply.", paramsPath, secret.field, provider.name),
		)
	}

	provider.models[resolved.upstreamModel] = contract.ConfigurationModelEntry{
		Capabilities:  []contract.ConfigurationCapabilityEntry{},
		DisplayName:   resolved.upstreamModel,
		Enabled:       true,
		UpstreamModel: resolved.upstreamModel,
	}

	targetTimeoutMS := int32(defaultTargetTimeoutMS)
	if router.hasTimeout {
		targetTimeoutMS = router.timeoutMS
	}
	if hasEntryTimeout {
		targetTimeoutMS = entryTimeoutMS
	}

	route := t.ensureRoute(entryPath, modelName, operation, router, targetTimeoutMS)
	route.targets = append(route.targets, contract.ConfigurationRouteTarget{
		Priority:      priority,
		Provider:      provider.name,
		ProviderModel: resolved.upstreamModel,
		TimeoutMs:     targetTimeoutMS,
		Weight:        weight,
	})
	if route.overallTimeoutMS < targetTimeoutMS {
		route.overallTimeoutMS = targetTimeoutMS
	}
	if attempts := int32(len(route.targets) + router.numRetries); attempts > route.maxAttempts {
		route.maxAttempts = attempts
	}
	return nil
}

type resolvedProvider struct {
	baseName      string
	kind          connectors.Kind
	authMode      connectors.AuthMode
	endpoint      string
	cloudRegion   string
	cloudProject  string
	deployment    string
	apiVersion    string
	upstreamModel string
}

func (t *translator) resolveProvider(
	paramsPath, rawModel, customProvider, apiBase, apiVersion, awsRegion, vertexProject, vertexLocation string,
	secret secretSpec,
) (resolvedProvider, error) {
	prefix, upstreamModel, hasSlash := strings.Cut(rawModel, "/")
	if !hasSlash {
		upstreamModel = rawModel
		prefix = customProvider
	} else {
		prefix = strings.ToLower(strings.TrimSpace(prefix))
		if customProvider != "" {
			prefix = customProvider
		}
	}
	if upstreamModel == "" {
		return resolvedProvider{}, problem.Invalid(paramsPath+".model", "Model name after provider prefix must not be empty.")
	}

	// Infer OpenAI when no prefix and no custom api_base is given.
	if prefix == "" && apiBase == "" {
		prefix = "openai"
	}

	switch prefix {
	case "openai":
		return resolvedProvider{
			baseName:      "openai",
			kind:          connectors.KindOpenAI,
			authMode:      connectors.AuthAPIKey,
			endpoint:      apiBase,
			upstreamModel: upstreamModel,
		}, nil
	case "anthropic":
		return resolvedProvider{
			baseName:      "anthropic",
			kind:          connectors.KindAnthropic,
			authMode:      connectors.AuthAPIKey,
			endpoint:      apiBase,
			upstreamModel: upstreamModel,
		}, nil
	case "gemini", "google":
		return resolvedProvider{
			baseName:      "gemini",
			kind:          connectors.KindGemini,
			authMode:      connectors.AuthAPIKey,
			endpoint:      apiBase,
			upstreamModel: upstreamModel,
		}, nil
	case "azure", "azure_ai":
		if apiBase == "" {
			return resolvedProvider{}, problem.Invalid(paramsPath+".api_base", "Azure OpenAI entries require litellm_params.api_base.")
		}
		if apiVersion == "" {
			apiVersion = defaultAzureAPIVersion
			t.warn(paramsPath+".api_version", "default_applied", fmt.Sprintf("Defaulted %s.api_version to %s.", paramsPath, defaultAzureAPIVersion))
		}
		return resolvedProvider{
			baseName:      "azure-" + sanitizeName(upstreamModel),
			kind:          connectors.KindAzureOpenAI,
			authMode:      connectors.AuthAPIKey,
			endpoint:      strings.TrimRight(apiBase, "/"),
			deployment:    upstreamModel,
			apiVersion:    apiVersion,
			upstreamModel: upstreamModel,
		}, nil
	case "bedrock", "bedrock_converse":
		if awsRegion == "" {
			awsRegion = defaultBedrockRegion
			t.warn(paramsPath+".aws_region_name", "default_applied", fmt.Sprintf("Defaulted %s.aws_region_name to %s.", paramsPath, defaultBedrockRegion))
		}
		authMode := connectors.AuthDefaultChain
		if secret.present {
			authMode = connectors.AuthStatic
		}
		return resolvedProvider{
			baseName:      "bedrock",
			kind:          connectors.KindBedrock,
			authMode:      authMode,
			endpoint:      apiBase,
			cloudRegion:   awsRegion,
			upstreamModel: upstreamModel,
		}, nil
	case "vertex_ai", "vertex_ai_beta":
		if vertexProject == "" {
			return resolvedProvider{}, problem.Invalid(paramsPath+".vertex_project", "Vertex AI entries require litellm_params.vertex_project.")
		}
		if vertexLocation == "" {
			vertexLocation = defaultVertexLocation
			t.warn(paramsPath+".vertex_location", "default_applied", fmt.Sprintf("Defaulted %s.vertex_location to %s.", paramsPath, defaultVertexLocation))
		}
		authMode := connectors.AuthADC
		if secret.present {
			authMode = connectors.AuthServiceAccount
		}
		return resolvedProvider{
			baseName:      "vertex-ai",
			kind:          connectors.KindVertexAI,
			authMode:      authMode,
			endpoint:      apiBase,
			cloudProject:  vertexProject,
			cloudRegion:   vertexLocation,
			upstreamModel: upstreamModel,
		}, nil
	default:
		if apiBase == "" {
			return resolvedProvider{}, problem.Invalid(
				paramsPath+".model",
				fmt.Sprintf("Unsupported LiteLLM provider prefix %q; specify litellm_params.api_base to import as an OpenAI-compatible provider.", prefix),
			)
		}
		baseName := sanitizeName(cmp.Or(prefix, "openai-compatible"))
		authMode := connectors.AuthNone
		if secret.present {
			authMode = connectors.AuthAPIKey
		}
		return resolvedProvider{
			baseName:      baseName,
			kind:          connectors.KindOpenAICompatible,
			authMode:      authMode,
			endpoint:      apiBase,
			upstreamModel: upstreamModel,
		}, nil
	}
}

func (t *translator) ensureProvider(resolved resolvedProvider, secret secretSpec) *providerBuilder {
	credID := secret.envName
	if credID == "" && secret.inline {
		credID = "__inline__"
	}
	key := providerKey{
		kind:         resolved.kind,
		authMode:     resolved.authMode,
		endpoint:     resolved.endpoint,
		cloudRegion:  resolved.cloudRegion,
		cloudProject: resolved.cloudProject,
		deployment:   resolved.deployment,
		apiVersion:   resolved.apiVersion,
		credIdentity: credID,
	}
	if existing, ok := t.providerByKey[key]; ok {
		if secret.inline {
			existing.inlineSecretStripped = true
		}
		return existing
	}

	base := resolved.baseName
	if len(base) > 90 {
		base = base[:90]
	}
	count := t.usedProviders[base]
	t.usedProviders[base] = count + 1
	name := base
	if count > 0 {
		name = fmt.Sprintf("%s-%d", base, count+1)
	}

	pb := &providerBuilder{
		name:                 name,
		kind:                 resolved.kind,
		authMode:             resolved.authMode,
		endpoint:             resolved.endpoint,
		cloudRegion:          resolved.cloudRegion,
		cloudProject:         resolved.cloudProject,
		deployment:           resolved.deployment,
		apiVersion:           resolved.apiVersion,
		sourceEnv:            secret.envName,
		inlineSecretStripped: secret.inline,
		models:               make(map[string]contract.ConfigurationModelEntry),
	}
	t.providers = append(t.providers, pb)
	t.providerByKey[key] = pb
	return pb
}

func (t *translator) ensureRoute(entryPath, modelName, operation string, router routerConfig, targetTimeoutMS int32) *routeBuilder {
	if existing, ok := t.routeByName[modelName]; ok {
		if !slices.Contains(existing.operations, operation) {
			existing.operations = append(existing.operations, operation)
		}
		return existing
	}

	slug := sanitizeRouteSlug(modelName)
	if slug != modelName {
		t.warn(entryPath+".model_name", "slug_normalized", fmt.Sprintf("Normalized route slug %q to %q.", modelName, slug))
	}
	baseSlug := slug
	for n := 2; ; n++ {
		if _, exists := t.usedSlugs[slug]; !exists {
			break
		}
		suffix := "-" + strconv.Itoa(n)
		if len(baseSlug)+len(suffix) > 128 {
			slug = baseSlug[:128-len(suffix)] + suffix
		} else {
			slug = baseSlug + suffix
		}
	}
	t.usedSlugs[slug] = struct{}{}

	overallTimeoutMS := int32(defaultOverallTimeoutMS)
	if router.hasTimeout {
		overallTimeoutMS = router.timeoutMS
	}
	if overallTimeoutMS < targetTimeoutMS {
		overallTimeoutMS = targetTimeoutMS
	}

	var retry *contract.RouteRetry
	if router.numRetries > 0 {
		baseBackoff := int64(defaultBaseBackoffMS)
		if router.hasRetryAfter {
			baseBackoff = router.retryAfterMS
		}
		maxBackoff := max(int64(defaultMaxBackoffMS), baseBackoff)
		if maxBackoff > maxBackoffMS {
			maxBackoff = maxBackoffMS
		}
		rule := contract.RetryRule{
			BaseBackoffMs:     baseBackoff,
			MaxBackoffMs:      maxBackoff,
			MaxRetries:        router.numRetries,
			RespectRetryAfter: true,
		}
		r := contract.RouteRetry{
			string(upstream.Connect):     rule,
			string(upstream.Timeout):     rule,
			string(upstream.RateLimit):   rule,
			string(upstream.ServerError): rule,
		}
		retry = &r
	}

	rb := &routeBuilder{
		modelName:        modelName,
		slug:             slug,
		operations:       []string{operation},
		overallTimeoutMS: overallTimeoutMS,
		maxAttempts:      int32(1 + router.numRetries),
		retry:            retry,
	}
	t.routes = append(t.routes, rb)
	t.routeByName[modelName] = rb
	t.slugByName[modelName] = slug
	return rb
}

func (t *translator) applyFallbacks(router routerConfig) {
	apply := func(rules []fallbackRule, condition contract.FallbackCondition) {
		for _, rule := range rules {
			src, ok := t.routeByName[rule.source]
			if !ok {
				t.warn(rule.path, "unknown_fallback_source", fmt.Sprintf("Fallback source %q is not declared in model_list; skipped.", rule.source))
				continue
			}
			for _, targetName := range rule.targets {
				targetSlug, exists := t.slugByName[targetName]
				if !exists {
					t.warn(rule.path, "unknown_fallback_target", fmt.Sprintf("Fallback target %q for %q is not declared in model_list; skipped.", targetName, rule.source))
					continue
				}
				if targetSlug == src.slug {
					t.warn(rule.path, "self_fallback_skipped", fmt.Sprintf("Self-fallback on %q was skipped.", rule.source))
					continue
				}
				idx := slices.IndexFunc(src.fallbacks, func(f contract.RouteFallback) bool { return f.Route == targetSlug })
				if idx >= 0 {
					if !slices.Contains(src.fallbacks[idx].On, condition) {
						src.fallbacks[idx].On = append(src.fallbacks[idx].On, condition)
					}
					continue
				}
				if len(src.fallbacks) >= maxFallbacks {
					t.warn(rule.path, "fallback_limit_exceeded", fmt.Sprintf("Route %q exceeded OpenLLMProxy limit of %d fallbacks; %q was skipped.", src.slug, maxFallbacks, targetSlug))
					continue
				}
				src.fallbacks = append(src.fallbacks, contract.RouteFallback{
					Route: targetSlug,
					On:    []contract.FallbackCondition{condition},
				})
			}
		}
	}

	apply(router.fallbacks, contract.FallbackCondition(routing.FallbackExhausted))
	apply(router.contextWindowFallbacks, contract.FallbackCondition(routing.FallbackContextWindow))
	apply(router.contentPolicyFallbacks, contract.FallbackCondition(routing.FallbackContentFilter))
}

func (t *translator) build() Result {
	sortedProviders := slices.Clone(t.providers)
	slices.SortFunc(sortedProviders, func(a, b *providerBuilder) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name)), cmp.Compare(a.name, b.name))
	})

	providers := make([]contract.ConfigurationProviderEntry, 0, len(sortedProviders))
	credentials := make([]contract.LiteLLMCredentialSlot, 0, len(sortedProviders))

	for _, pb := range sortedProviders {
		profileID, profileRev := connectors.ProfileDefaults(pb.kind, "", "")
		cfg := contract.ProviderConfiguration{
			Kind:            contract.ProviderKind(pb.kind),
			AuthMode:        contract.ProviderAuthMode(pb.authMode),
			ProfileId:       profileID,
			ProfileRevision: profileRev,
		}
		if pb.endpoint != "" {
			cfg.Endpoint = nullable.NewNullableWithValue(pb.endpoint)
		}
		if pb.cloudRegion != "" {
			cfg.CloudRegion = nullable.NewNullableWithValue(pb.cloudRegion)
		}
		if pb.cloudProject != "" {
			cfg.CloudProject = nullable.NewNullableWithValue(pb.cloudProject)
		}
		if pb.deployment != "" {
			cfg.Deployment = nullable.NewNullableWithValue(pb.deployment)
		}
		if pb.apiVersion != "" {
			cfg.ApiVersion = nullable.NewNullableWithValue(pb.apiVersion)
		}

		models := make([]contract.ConfigurationModelEntry, 0, len(pb.models))
		for _, m := range pb.models {
			models = append(models, m)
		}
		slices.SortFunc(models, func(a, b contract.ConfigurationModelEntry) int {
			return cmp.Compare(a.UpstreamModel, b.UpstreamModel)
		})

		slot := contract.ConfigurationSlotEntry{
			Name:      "primary",
			IsDefault: true,
			Enabled:   true,
			Position:  0,
			Priority:  0,
			Weight:    1,
			Limits: contract.ConfigurationSlotLimits{
				MaxConcurrency:    nullable.NewNullNullable[int64](),
				RequestsPerMinute: nullable.NewNullNullable[int64](),
				TokensPerMinute:   nullable.NewNullNullable[int64](),
			},
			Restrictions: contract.ConfigurationSlotRestrictions{
				AllowedApiKeys: []string{},
				AllowedModels:  []string{},
				AllowedRoutes:  []string{},
			},
		}
		if connectors.SecretRequired(pb.authMode) {
			ref := pb.name + "/primary"
			slot.CredentialRef = nullable.NewNullableWithValue(ref)
			cred := contract.LiteLLMCredentialSlot{
				CredentialRef:        ref,
				Provider:             pb.name,
				InlineSecretStripped: pb.inlineSecretStripped,
			}
			if pb.sourceEnv != "" {
				env := pb.sourceEnv
				cred.SourceEnv = &env
			}
			credentials = append(credentials, cred)
		} else {
			slot.CredentialRef = nullable.NewNullNullable[string]()
		}

		providers = append(providers, contract.ConfigurationProviderEntry{
			Name:          pb.name,
			Project:       nullable.NewNullNullable[string](),
			Configuration: cfg,
			Models:        models,
			Slots:         []contract.ConfigurationSlotEntry{slot},
		})
	}

	sortedRoutes := slices.Clone(t.routes)
	slices.SortFunc(sortedRoutes, func(a, b *routeBuilder) int {
		return cmp.Compare(a.slug, b.slug)
	})

	routes := make([]contract.ConfigurationRouteEntry, 0, len(sortedRoutes))
	for _, rb := range sortedRoutes {
		entry := contract.ConfigurationRouteEntry{
			Slug:             rb.slug,
			Project:          nullable.NewNullNullable[string](),
			Operations:       rb.operations,
			OverallTimeoutMs: rb.overallTimeoutMS,
			MaxAttempts:      rb.maxAttempts,
			Retry:            rb.retry,
			RoutingPolicy:    nullable.NewNullNullable[contract.RoutingPolicy](),
			Targets:          rb.targets,
		}
		if len(rb.fallbacks) > 0 {
			fb := rb.fallbacks
			entry.Fallbacks = &fb
		}
		routes = append(routes, entry)
	}

	warnings := t.warnings
	if warnings == nil {
		warnings = []contract.LiteLLMImportWarning{}
	}

	return Result{
		Document: contract.ConfigurationDocument{
			ApiVersion: contract.ConfigurationDocumentApiVersionOpenllmproxyDevconfigv2,
			Projects:   []contract.ConfigurationProjectEntry{},
			Providers:  providers,
			Routes:     routes,
			Pricing:    nullable.NewNullNullable[contract.ConfigurationPricingEntry](),
		},
		RequiredCredentials: credentials,
		Warnings:            warnings,
	}
}

func parseSecret(raw, field string) secretSpec {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return secretSpec{}
	}
	if envName, ok := strings.CutPrefix(trimmed, "os.environ/"); ok {
		envName = strings.TrimSpace(envName)
		return secretSpec{present: true, envName: envName, field: field}
	}
	return secretSpec{present: true, inline: true, field: field}
}

func mergeSecret(existing, next secretSpec) secretSpec {
	if !next.present {
		return existing
	}
	if !existing.present {
		return next
	}
	merged := existing
	if merged.envName == "" && next.envName != "" {
		merged.envName = next.envName
	}
	if next.inline {
		merged.inline = true
		if merged.field == "" {
			merged.field = next.field
		}
	}
	return merged
}

func parseFloat(node *yaml.Node) (float64, bool) {
	if node == nil || node.Kind != yaml.ScalarNode {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(node.Value), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func parseInt(node *yaml.Node) (int, bool) {
	if node == nil || node.Kind != yaml.ScalarNode {
		return 0, false
	}
	v, err := strconv.Atoi(strings.TrimSpace(node.Value))
	if err != nil {
		return 0, false
	}
	return v, true
}

func clampTimeoutMS(seconds float64) int32 {
	ms := int64(math.Round(seconds * 1000))
	if ms < minTimeoutMS {
		ms = minTimeoutMS
	}
	if ms > maxTimeoutMS {
		ms = maxTimeoutMS
	}
	return int32(ms)
}

func sanitizeName(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if out == "" {
		return "provider"
	}
	return out
}

func sanitizeRouteSlug(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if ids.ValidRouteSlug(trimmed) {
		return trimmed
	}
	var b strings.Builder
	for _, r := range trimmed {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '.' || r == '_' || r == ':' || r == '@' || r == '-':
			if b.Len() > 0 {
				b.WriteRune(r)
			}
		default:
			if b.Len() > 0 {
				b.WriteByte('-')
			}
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > 128 {
		out = out[:128]
	}
	if !ids.ValidRouteSlug(out) {
		return "route"
	}
	return out
}
