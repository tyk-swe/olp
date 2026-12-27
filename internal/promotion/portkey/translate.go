package portkey

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/promotion/importdoc"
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
	maxFallbacks            = 4
	maxWeight               = 1000000
	defaultAzureAPIVersion  = "2024-10-21"
	defaultBedrockRegion    = "us-east-1"
	defaultVertexLocation   = "us-central1"
	defaultRouteSlug        = "portkey-default"
)

// Result holds the translated secret-free OpenLLMProxy configuration document,
// required credential slots, and structured warnings for unsupported directives.
type Result struct {
	Document            contract.ConfigurationDocument
	RequiredCredentials []contract.PortkeyCredentialSlot
	Warnings            []contract.PortkeyImportWarning
}

// Translate parses a Portkey AI Gateway JSON config document and maps supported
// strategies, targets, retry policies, and timeouts into a secret-free
// OpenLLMProxy ConfigurationDocument.
func Translate(rawJSON string) (Result, error) {
	if strings.TrimSpace(rawJSON) == "" {
		return Result{}, problem.Invalid("json", "Send a Portkey config JSON document.")
	}

	root, err := decodeJSONObject([]byte(rawJSON), "json")
	if err != nil {
		return Result{}, err
	}

	t := &translator{
		builder: importdoc.NewBuilder(),
	}

	if _, err := t.translateNode("", root, nodeDefaults{}, 0); err != nil {
		return Result{}, err
	}

	if t.builder.RouteCount() == 0 {
		return Result{}, problem.Invalid("targets", "Declare at least one valid Portkey target.")
	}

	return t.build(), nil
}

type translator struct {
	builder  *importdoc.Builder
	warnings []contract.PortkeyImportWarning
}

type retrySpec struct {
	present           bool
	attempts          int
	onStatusCodes     []int
	respectRetryAfter bool
}

type strategySpec struct {
	present       bool
	mode          string
	onStatusCodes []int
}

type nodeDefaults struct {
	timeoutMS  int32
	hasTimeout bool
	retry      retrySpec
}

type secretSpec struct {
	present        bool
	inline         bool
	strippedFields []string
}

type parsedNode struct {
	path           string
	name           string
	strategy       strategySpec
	hasTargets     bool
	targets        []json.RawMessage
	provider       string
	model          string
	weight         float64
	hasWeight      bool
	customHost     string
	resourceName   string
	deploymentID   string
	apiVersion     string
	awsRegion      string
	vertexProject  string
	vertexRegion   string
	timeoutMS      int32
	hasTimeout     bool
	retry          retrySpec
	secret         secretSpec
	hasVirtualKey  bool
	hasInlineCloud bool
}

func (t *translator) warn(path, code, message string) {
	t.warnings = append(t.warnings, contract.PortkeyImportWarning{
		Path:    path,
		Code:    code,
		Message: message,
	})
}

func (t *translator) warnUnsupportedKey(path string) {
	t.warn(path, "unsupported_key", path+" is not imported by OpenLLMProxy.")
}

func (t *translator) translateNode(path string, obj map[string]json.RawMessage, inherited nodeDefaults, depth int) (*importdoc.Route, error) {
	node, err := t.parseNode(path, obj)
	if err != nil {
		return nil, err
	}

	effDefaults := inherited
	if node.hasTimeout {
		effDefaults.timeoutMS = node.timeoutMS
		effDefaults.hasTimeout = true
	}
	if node.retry.present {
		effDefaults.retry = node.retry
	}

	// Leaf node (no targets array).
	if !node.hasTargets {
		if node.strategy.present && (node.strategy.mode == "loadbalance" || node.strategy.mode == "fallback") {
			return nil, problem.Invalid(joinPath(path, "targets"), fmt.Sprintf("Portkey %s strategy requires at least one target.", node.strategy.mode))
		}
		return t.buildSingleLeafRoute(node, effDefaults)
	}

	if len(node.targets) == 0 {
		return nil, problem.Invalid(joinPath(path, "targets"), "targets must be a non-empty JSON array.")
	}

	mode := node.strategy.mode
	if mode == "" {
		if len(node.targets) == 1 {
			mode = "single"
		} else {
			mode = "fallback"
			t.warn(joinPath(path, "strategy.mode"), "default_applied", "Defaulted omitted strategy.mode with multiple targets to fallback.")
		}
	}

	switch mode {
	case "single":
		if len(node.targets) > 1 {
			t.warn(joinPath(path, "targets"), "extra_targets_ignored", "Portkey single strategy uses only targets[0]; additional targets were skipped.")
		}
		return t.translateSingleTarget(joinPath(path, "targets[0]"), node.targets[0], node.name, effDefaults, depth)

	case "loadbalance":
		return t.translateLoadbalance(node, effDefaults)

	case "fallback":
		if depth > 0 {
			t.warn(joinPath(path, "strategy"), "nested_strategy_unsupported", "Nested fallback strategies beyond depth 1 are not supported by OpenLLMProxy; flattening first target.")
			return t.translateSingleTarget(joinPath(path, "targets[0]"), node.targets[0], node.name, effDefaults, depth)
		}
		return t.translateFallback(node, effDefaults, depth)

	default:
		t.warn(joinPath(path, "strategy.mode"), "unsupported_strategy", fmt.Sprintf("Portkey strategy mode %q is not natively supported by OpenLLMProxy; importing targets as fallback.", mode))
		if depth > 0 {
			return t.translateSingleTarget(joinPath(path, "targets[0]"), node.targets[0], node.name, effDefaults, depth)
		}
		return t.translateFallback(node, effDefaults, depth)
	}
}

func (t *translator) translateSingleTarget(childPath string, raw json.RawMessage, parentName string, inherited nodeDefaults, depth int) (*importdoc.Route, error) {
	childObj, err := decodeJSONObject(raw, childPath)
	if err != nil {
		return nil, err
	}
	if parentName != "" {
		if _, hasName := childObj["name"]; !hasName {
			encoded, _ := json.Marshal(parentName)
			childObj["name"] = encoded
		}
	}
	childNode, err := t.parseNode(childPath, childObj)
	if err != nil {
		return nil, err
	}
	if childNode.hasTargets {
		if depth > 0 {
			t.warn(joinPath(childPath, "targets"), "nested_strategy_unsupported", "Nested strategy exceeds OpenLLMProxy route depth limit; skipped.")
			return nil, nil
		}
		return t.translateNode(childPath, childObj, inherited, depth+1)
	}
	effDefaults := mergeDefaults(inherited, childNode)
	return t.buildSingleLeafRoute(childNode, effDefaults)
}

func (t *translator) translateLoadbalance(node parsedNode, effDefaults nodeDefaults) (*importdoc.Route, error) {
	type weightedLeaf struct {
		node     parsedNode
		defaults nodeDefaults
	}
	var leaves []weightedLeaf
	for i, raw := range node.targets {
		childPath := joinPath(node.path, fmt.Sprintf("targets[%d]", i))
		childObj, err := decodeJSONObject(raw, childPath)
		if err != nil {
			return nil, err
		}
		childNode, err := t.parseNode(childPath, childObj)
		if err != nil {
			return nil, err
		}
		if childNode.hasTargets || childNode.strategy.present {
			warnPath := joinPath(childPath, "strategy")
			if !childNode.strategy.present {
				warnPath = joinPath(childPath, "targets")
			}
			t.warn(warnPath, "nested_strategy_unsupported", "Nested strategies inside a loadbalance target are not supported by OpenLLMProxy; skipped.")
			continue
		}
		leaves = append(leaves, weightedLeaf{
			node:     childNode,
			defaults: mergeDefaults(effDefaults, childNode),
		})
	}
	if len(leaves) == 0 {
		return nil, problem.Invalid(joinPath(node.path, "targets"), "loadbalance strategy requires at least one leaf target.")
	}

	rawWeights := make([]float64, len(leaves))
	for i, leaf := range leaves {
		if leaf.node.hasWeight {
			rawWeights[i] = leaf.node.weight
		} else {
			rawWeights[i] = 1
		}
	}
	weights := normalizeWeights(rawWeights)

	var routeTargets []contract.ConfigurationRouteTarget
	var overallTimeoutMS int32 = defaultOverallTimeoutMS
	if effDefaults.hasTimeout {
		overallTimeoutMS = effDefaults.timeoutMS
	}
	firstModel := ""
	for i, leaf := range leaves {
		target, upstreamModel, err := t.resolveAndBuildTarget(leaf.node, leaf.defaults, 0, weights[i])
		if err != nil {
			return nil, err
		}
		if firstModel == "" {
			firstModel = upstreamModel
		}
		if target.TimeoutMs > overallTimeoutMS {
			overallTimeoutMS = target.TimeoutMs
		}
		routeTargets = append(routeTargets, target)
	}

	retry, numRetries := buildRetry(effDefaults.retry)
	slugSource := cmp.Or(node.name, firstModel, defaultRouteSlug)
	slug := t.allocateSlug(joinPath(node.path, "name"), slugSource)
	maxAttempts := int32(max(1+numRetries, len(routeTargets)+numRetries))

	rb := &importdoc.Route{
		Slug:             slug,
		Operations:       []string{"generation"},
		OverallTimeoutMS: overallTimeoutMS,
		MaxAttempts:      maxAttempts,
		Retry:            retry,
		Targets:          routeTargets,
	}
	t.builder.AddRoute(rb)
	return rb, nil
}

func (t *translator) translateFallback(node parsedNode, effDefaults nodeDefaults, depth int) (*importdoc.Route, error) {
	conditions := fallbackConditions(node.strategy.onStatusCodes)

	var primary *importdoc.Route
	for i, raw := range node.targets {
		childPath := joinPath(node.path, fmt.Sprintf("targets[%d]", i))
		childObj, err := decodeJSONObject(raw, childPath)
		if err != nil {
			return nil, err
		}
		if i == 0 && node.name != "" {
			if _, hasName := childObj["name"]; !hasName {
				encoded, _ := json.Marshal(node.name)
				childObj["name"] = encoded
			}
		}

		if primary != nil && len(primary.Fallbacks) >= maxFallbacks {
			t.warn(childPath, "fallback_limit_exceeded", fmt.Sprintf("Route %q exceeded OpenLLMProxy limit of %d fallbacks; %s was skipped.", primary.Slug, maxFallbacks, childPath))
			continue
		}

		childRoute, err := t.translateNode(childPath, childObj, effDefaults, depth+1)
		if err != nil {
			return nil, err
		}
		if childRoute == nil {
			continue
		}
		if primary == nil {
			primary = childRoute
			continue
		}
		if childRoute.Slug == primary.Slug {
			t.warn(childPath, "self_fallback_skipped", fmt.Sprintf("Self-fallback on %q was skipped.", primary.Slug))
			continue
		}
		primary.Fallbacks = append(primary.Fallbacks, contract.RouteFallback{
			Route: childRoute.Slug,
			On:    slices.Clone(conditions),
		})
	}
	if primary == nil {
		return nil, problem.Invalid(joinPath(node.path, "targets"), "fallback strategy requires at least one valid target.")
	}
	return primary, nil
}

func (t *translator) buildSingleLeafRoute(node parsedNode, defaults nodeDefaults) (*importdoc.Route, error) {
	target, upstreamModel, err := t.resolveAndBuildTarget(node, defaults, 0, 1)
	if err != nil {
		return nil, err
	}

	overallTimeoutMS := int32(defaultOverallTimeoutMS)
	if defaults.hasTimeout {
		overallTimeoutMS = defaults.timeoutMS
	}
	if overallTimeoutMS < target.TimeoutMs {
		overallTimeoutMS = target.TimeoutMs
	}

	retry, numRetries := buildRetry(defaults.retry)
	slugSource := cmp.Or(node.name, upstreamModel, defaultRouteSlug)
	slugPath := joinPath(node.path, "override_params.model")
	if node.name != "" {
		slugPath = joinPath(node.path, "name")
	}
	slug := t.allocateSlug(slugPath, slugSource)

	rb := &importdoc.Route{
		Slug:             slug,
		Operations:       []string{"generation"},
		OverallTimeoutMS: overallTimeoutMS,
		MaxAttempts:      int32(1 + numRetries),
		Retry:            retry,
		Targets:          []contract.ConfigurationRouteTarget{target},
	}
	t.builder.AddRoute(rb)
	return rb, nil
}

func (t *translator) resolveAndBuildTarget(node parsedNode, defaults nodeDefaults, priority, weight int32) (contract.ConfigurationRouteTarget, string, error) {
	resolved, err := t.resolveProvider(node)
	if err != nil {
		return contract.ConfigurationRouteTarget{}, "", err
	}

	provider := t.builder.EnsureProvider(importdoc.ProviderSpec{
		BaseName:             resolved.baseName,
		Kind:                 resolved.kind,
		AuthMode:             resolved.authMode,
		Endpoint:             resolved.endpoint,
		CloudRegion:          resolved.cloudRegion,
		CloudProject:         resolved.cloudProject,
		Deployment:           resolved.deployment,
		APIVersion:           resolved.apiVersion,
		InlineSecretStripped: node.secret.inline,
	})
	if node.secret.inline && connectors.SecretRequired(provider.AuthMode) {
		for _, field := range node.secret.strippedFields {
			fieldPath := joinPath(node.path, field)
			t.warn(
				fieldPath,
				"inline_secret_stripped",
				fmt.Sprintf("Inline secret in %s was stripped; bind credential %s/primary during plan or apply.", fieldPath, provider.Name),
			)
		}
	}

	provider.AddModel(resolved.upstreamModel)

	targetTimeoutMS := int32(defaultTargetTimeoutMS)
	if defaults.hasTimeout {
		targetTimeoutMS = defaults.timeoutMS
	}

	return contract.ConfigurationRouteTarget{
		Priority:      priority,
		Provider:      provider.Name,
		ProviderModel: resolved.upstreamModel,
		TimeoutMs:     targetTimeoutMS,
		Weight:        weight,
	}, resolved.upstreamModel, nil
}

func (t *translator) parseNode(path string, obj map[string]json.RawMessage) (parsedNode, error) {
	node := parsedNode{path: path}
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		raw := obj[key]
		if isJSONNull(raw) {
			continue
		}
		fieldPath := joinPath(path, key)
		switch key {
		case "name":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			node.name = strings.TrimSpace(v)
		case "strategy":
			strat, err := t.parseStrategy(fieldPath, raw)
			if err != nil {
				return parsedNode{}, err
			}
			node.strategy = strat
		case "targets":
			var arr []json.RawMessage
			if err := json.Unmarshal(raw, &arr); err != nil {
				return parsedNode{}, problem.Invalid(fieldPath, fieldPath+" must be a JSON array.")
			}
			node.hasTargets = true
			node.targets = arr
		case "provider":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			node.provider = strings.ToLower(strings.TrimSpace(v))
		case "override_params":
			model, err := t.parseOverrideParams(fieldPath, raw)
			if err != nil {
				return parsedNode{}, err
			}
			node.model = model
		case "weight":
			w, err := decodeFloat(raw, fieldPath)
			if err != nil || w <= 0 {
				return parsedNode{}, problem.Invalid(fieldPath, fieldPath+" must be a positive number.")
			}
			node.weight = w
			node.hasWeight = true
		case "custom_host":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			node.customHost = strings.TrimSpace(v)
		case "resource_name", "azure_resource_name":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if node.resourceName == "" {
				node.resourceName = strings.TrimSpace(v)
			}
		case "deployment_id", "azure_deployment_id":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if node.deploymentID == "" {
				node.deploymentID = strings.TrimSpace(v)
			}
		case "api_version", "azure_api_version":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if node.apiVersion == "" {
				node.apiVersion = strings.TrimSpace(v)
			}
		case "aws_region", "aws_region_name":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if node.awsRegion == "" {
				node.awsRegion = strings.TrimSpace(v)
			}
		case "vertex_project_id", "vertex_project":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if node.vertexProject == "" {
				node.vertexProject = strings.TrimSpace(v)
			}
		case "vertex_region", "vertex_location":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if node.vertexRegion == "" {
				node.vertexRegion = strings.TrimSpace(v)
			}
		case "request_timeout":
			ms, err := decodeFloat(raw, fieldPath)
			if err != nil || ms <= 0 {
				return parsedNode{}, problem.Invalid(fieldPath, fieldPath+" must be a positive number of milliseconds.")
			}
			clamped := clampTimeoutMS(ms)
			if math.Round(ms) != float64(clamped) {
				t.warn(fieldPath, "value_clamped", fmt.Sprintf("%s was clamped to OpenLLMProxy timeout bounds (%d..%d ms).", fieldPath, minTimeoutMS, maxTimeoutMS))
			}
			node.timeoutMS = clamped
			node.hasTimeout = true
		case "retry":
			r, err := t.parseRetry(fieldPath, raw)
			if err != nil {
				return parsedNode{}, err
			}
			node.retry = r
		case "api_key":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if strings.TrimSpace(v) != "" {
				node.secret.recordInline(key)
			}
		case "virtual_key":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if strings.TrimSpace(v) != "" {
				node.hasVirtualKey = true
				node.secret.recordInline(key)
			}
		case "aws_access_key_id", "aws_secret_access_key", "aws_session_token":
			v, err := decodeString(raw, fieldPath)
			if err != nil {
				return parsedNode{}, err
			}
			if strings.TrimSpace(v) != "" {
				node.hasInlineCloud = true
				node.secret.recordInline(key)
			}
		case "vertex_service_account_json":
			// Portkey accepts either a JSON string or an inline JSON object for Vertex service accounts.
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) > 0 && string(trimmed) != `""` && string(trimmed) != `{}` {
				node.hasInlineCloud = true
				node.secret.recordInline(key)
			}
		default:
			t.warnUnsupportedKey(fieldPath)
		}
	}
	return node, nil
}

func (s *secretSpec) recordInline(field string) {
	s.present = true
	s.inline = true
	s.strippedFields = append(s.strippedFields, field)
}

func (t *translator) parseStrategy(path string, raw json.RawMessage) (strategySpec, error) {
	obj, err := decodeJSONObject(raw, path)
	if err != nil {
		return strategySpec{}, err
	}
	spec := strategySpec{present: true}
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		val := obj[key]
		if isJSONNull(val) {
			continue
		}
		fieldPath := joinPath(path, key)
		switch key {
		case "mode":
			v, err := decodeString(val, fieldPath)
			if err != nil {
				return strategySpec{}, err
			}
			spec.mode = strings.ToLower(strings.TrimSpace(v))
		case "on_status_codes":
			codes, err := decodeIntSlice(val, fieldPath)
			if err != nil {
				return strategySpec{}, err
			}
			spec.onStatusCodes = codes
		default:
			t.warnUnsupportedKey(fieldPath)
		}
	}
	return spec, nil
}

func (t *translator) parseOverrideParams(path string, raw json.RawMessage) (string, error) {
	obj, err := decodeJSONObject(raw, path)
	if err != nil {
		return "", err
	}
	var model string
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		val := obj[key]
		if isJSONNull(val) {
			continue
		}
		fieldPath := joinPath(path, key)
		if key == "model" {
			v, err := decodeString(val, fieldPath)
			if err != nil {
				return "", err
			}
			model = strings.TrimSpace(v)
		} else {
			t.warnUnsupportedKey(fieldPath)
		}
	}
	return model, nil
}

func (t *translator) parseRetry(path string, raw json.RawMessage) (retrySpec, error) {
	obj, err := decodeJSONObject(raw, path)
	if err != nil {
		return retrySpec{}, err
	}
	spec := retrySpec{
		present:           true,
		respectRetryAfter: true,
	}
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		val := obj[key]
		if isJSONNull(val) {
			continue
		}
		fieldPath := joinPath(path, key)
		switch key {
		case "attempts":
			n, err := decodeInt(val, fieldPath)
			if err != nil || n < 0 {
				return retrySpec{}, problem.Invalid(fieldPath, fieldPath+" must be a non-negative integer.")
			}
			if n > maxRetries {
				t.warn(fieldPath, "value_clamped", fmt.Sprintf("%s was clamped to OpenLLMProxy maximum of %d retries.", fieldPath, maxRetries))
				n = maxRetries
			}
			spec.attempts = n
		case "on_status_codes":
			codes, err := decodeIntSlice(val, fieldPath)
			if err != nil {
				return retrySpec{}, err
			}
			spec.onStatusCodes = codes
		case "use_retry_after_header":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return retrySpec{}, problem.Invalid(fieldPath, fieldPath+" must be a boolean.")
			}
			spec.respectRetryAfter = b
		default:
			t.warnUnsupportedKey(fieldPath)
		}
	}
	return spec, nil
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

func (t *translator) resolveProvider(node parsedNode) (resolvedProvider, error) {
	providerPath := joinPath(node.path, "provider")
	if node.provider == "" {
		if node.hasVirtualKey {
			return resolvedProvider{}, problem.Invalid(providerPath, "Specify provider alongside virtual_key; OpenLLMProxy cannot resolve Portkey-hosted virtual keys.")
		}
		return resolvedProvider{}, problem.Invalid(providerPath, "Each Portkey target requires a provider.")
	}

	upstreamModel := node.model
	if upstreamModel == "" && (node.provider == "azure-openai" || node.provider == "azure") {
		upstreamModel = node.deploymentID
	}
	if upstreamModel == "" {
		return resolvedProvider{}, problem.Invalid(joinPath(node.path, "override_params.model"), "Each Portkey target requires override_params.model (or deployment_id for Azure OpenAI).")
	}

	switch node.provider {
	case "openai":
		return resolvedProvider{
			baseName:      "openai",
			kind:          connectors.KindOpenAI,
			authMode:      connectors.AuthAPIKey,
			endpoint:      node.customHost,
			upstreamModel: upstreamModel,
		}, nil
	case "anthropic":
		return resolvedProvider{
			baseName:      "anthropic",
			kind:          connectors.KindAnthropic,
			authMode:      connectors.AuthAPIKey,
			endpoint:      node.customHost,
			upstreamModel: upstreamModel,
		}, nil
	case "google", "gemini":
		return resolvedProvider{
			baseName:      "gemini",
			kind:          connectors.KindGemini,
			authMode:      connectors.AuthAPIKey,
			endpoint:      node.customHost,
			upstreamModel: upstreamModel,
		}, nil
	case "azure-openai", "azure":
		endpoint := strings.TrimRight(node.customHost, "/")
		if endpoint == "" && node.resourceName != "" {
			endpoint = fmt.Sprintf("https://%s.openai.azure.com", node.resourceName)
		}
		if endpoint == "" {
			return resolvedProvider{}, problem.Invalid(joinPath(node.path, "resource_name"), "Azure OpenAI targets require resource_name or custom_host.")
		}
		deployment := cmp.Or(node.deploymentID, upstreamModel)
		apiVersion := node.apiVersion
		if apiVersion == "" {
			apiVersion = defaultAzureAPIVersion
			t.warn(joinPath(node.path, "api_version"), "default_applied", fmt.Sprintf("Defaulted %s to %s.", joinPath(node.path, "api_version"), defaultAzureAPIVersion))
		}
		return resolvedProvider{
			baseName:      "azure-" + importdoc.SanitizeName(deployment),
			kind:          connectors.KindAzureOpenAI,
			authMode:      connectors.AuthAPIKey,
			endpoint:      endpoint,
			deployment:    deployment,
			apiVersion:    apiVersion,
			upstreamModel: upstreamModel,
		}, nil
	case "bedrock", "aws-bedrock":
		region := node.awsRegion
		if region == "" {
			region = defaultBedrockRegion
			t.warn(joinPath(node.path, "aws_region"), "default_applied", fmt.Sprintf("Defaulted %s to %s.", joinPath(node.path, "aws_region"), defaultBedrockRegion))
		}
		authMode := connectors.AuthDefaultChain
		if node.secret.present {
			authMode = connectors.AuthStatic
		}
		return resolvedProvider{
			baseName:      "bedrock",
			kind:          connectors.KindBedrock,
			authMode:      authMode,
			endpoint:      node.customHost,
			cloudRegion:   region,
			upstreamModel: upstreamModel,
		}, nil
	case "vertex-ai", "vertex":
		if node.vertexProject == "" {
			return resolvedProvider{}, problem.Invalid(joinPath(node.path, "vertex_project_id"), "Vertex AI targets require vertex_project_id.")
		}
		region := node.vertexRegion
		if region == "" {
			region = defaultVertexLocation
			t.warn(joinPath(node.path, "vertex_region"), "default_applied", fmt.Sprintf("Defaulted %s to %s.", joinPath(node.path, "vertex_region"), defaultVertexLocation))
		}
		authMode := connectors.AuthADC
		if node.secret.present {
			authMode = connectors.AuthServiceAccount
		}
		return resolvedProvider{
			baseName:      "vertex-ai",
			kind:          connectors.KindVertexAI,
			authMode:      authMode,
			endpoint:      node.customHost,
			cloudProject:  node.vertexProject,
			cloudRegion:   region,
			upstreamModel: upstreamModel,
		}, nil
	default:
		if node.customHost == "" {
			return resolvedProvider{}, problem.Invalid(
				providerPath,
				fmt.Sprintf("Unsupported Portkey provider %q; specify custom_host to import as an OpenAI-compatible provider.", node.provider),
			)
		}
		authMode := connectors.AuthNone
		if node.secret.present {
			authMode = connectors.AuthAPIKey
		}
		return resolvedProvider{
			baseName:      importdoc.SanitizeName(node.provider),
			kind:          connectors.KindOpenAICompatible,
			authMode:      authMode,
			endpoint:      node.customHost,
			upstreamModel: upstreamModel,
		}, nil
	}
}

func (t *translator) allocateSlug(warnPath, raw string) string {
	slug, normalized := t.builder.AllocateRouteSlug(raw)
	if normalized && raw != defaultRouteSlug {
		t.warn(warnPath, "slug_normalized", fmt.Sprintf("Normalized route slug %q to %q.", raw, slug))
	}
	return slug
}

func (t *translator) build() Result {
	doc, slots := t.builder.Build()
	credentials := make([]contract.PortkeyCredentialSlot, 0, len(slots))
	for _, slot := range slots {
		credentials = append(credentials, contract.PortkeyCredentialSlot{
			CredentialRef:        slot.CredentialRef,
			InlineSecretStripped: slot.InlineSecretStripped,
			Provider:             slot.Provider,
			SourceEnv:            slot.SourceEnv,
		})
	}

	warnings := t.warnings
	if warnings == nil {
		warnings = []contract.PortkeyImportWarning{}
	}

	return Result{
		Document:            doc,
		RequiredCredentials: credentials,
		Warnings:            warnings,
	}
}

func mergeDefaults(parent nodeDefaults, node parsedNode) nodeDefaults {
	out := parent
	if node.hasTimeout {
		out.timeoutMS = node.timeoutMS
		out.hasTimeout = true
	}
	if node.retry.present {
		out.retry = node.retry
	}
	return out
}

func buildRetry(spec retrySpec) (*contract.RouteRetry, int) {
	if !spec.present || spec.attempts <= 0 {
		return nil, 0
	}
	rule := contract.RetryRule{
		BaseBackoffMs:     defaultBaseBackoffMS,
		MaxBackoffMs:      defaultMaxBackoffMS,
		MaxRetries:        spec.attempts,
		RespectRetryAfter: spec.respectRetryAfter,
	}
	r := make(contract.RouteRetry)
	if len(spec.onStatusCodes) == 0 {
		r[string(upstream.Connect)] = rule
		r[string(upstream.Timeout)] = rule
		r[string(upstream.RateLimit)] = rule
		r[string(upstream.ServerError)] = rule
		return &r, spec.attempts
	}
	for _, code := range spec.onStatusCodes {
		switch {
		case code == 429:
			r[string(upstream.RateLimit)] = rule
		case code == 408 || code == 504:
			r[string(upstream.Timeout)] = rule
		case code == 502 || code == 503:
			r[string(upstream.Connect)] = rule
			r[string(upstream.ServerError)] = rule
		case code >= 500 && code < 600:
			r[string(upstream.ServerError)] = rule
		}
	}
	if len(r) == 0 {
		r[string(upstream.Connect)] = rule
		r[string(upstream.Timeout)] = rule
		r[string(upstream.RateLimit)] = rule
		r[string(upstream.ServerError)] = rule
	}
	return &r, spec.attempts
}

func fallbackConditions(statusCodes []int) []contract.FallbackCondition {
	if len(statusCodes) > 0 && slices.Equal(statusCodes, []int{429}) {
		return []contract.FallbackCondition{contract.FallbackCondition(routing.FallbackRateLimit)}
	}
	return []contract.FallbackCondition{contract.FallbackCondition(routing.FallbackExhausted)}
}

func normalizeWeights(raw []float64) []int32 {
	allInt := true
	for _, w := range raw {
		if w < 1 || math.Floor(w) != w {
			allInt = false
			break
		}
	}
	scale := 1.0
	if !allInt {
		scale = 100.0
		for _, w := range raw {
			if math.Abs(w*100-math.Round(w*100)) > 1e-6 {
				scale = 1000.0
				break
			}
		}
	}
	out := make([]int32, len(raw))
	for i, w := range raw {
		v := math.Round(w * scale)
		v = min(max(v, 1), maxWeight)
		out[i] = int32(v)
	}
	return out
}

func clampTimeoutMS(ms float64) int32 {
	return int32(min(max(math.Round(ms), minTimeoutMS), maxTimeoutMS))
}

func joinPath(prefix, segment string) string {
	if prefix == "" {
		return segment
	}
	if strings.HasPrefix(segment, "[") {
		return prefix + segment
	}
	return prefix + "." + segment
}

func decodeJSONObject(raw []byte, field string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		return nil, problem.Invalid(field, err.Error())
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, problem.Invalid(field, "Unexpected trailing content after JSON object.")
	}
	if obj == nil {
		return nil, problem.Invalid(field, "Portkey configuration must be a JSON object.")
	}
	return obj, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeString(raw json.RawMessage, field string) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", problem.Invalid(field, field+" must be a string.")
	}
	return s, nil
}

func decodeFloat(raw json.RawMessage, field string) (float64, error) {
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, problem.Invalid(field, field+" must be a finite number.")
	}
	return v, nil
}

func decodeInt(raw json.RawMessage, field string) (int, error) {
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
		return 0, problem.Invalid(field, field+" must be an integer.")
	}
	return int(v), nil
}

func decodeIntSlice(raw json.RawMessage, field string) ([]int, error) {
	var rawVals []json.RawMessage
	if err := json.Unmarshal(raw, &rawVals); err != nil {
		return nil, problem.Invalid(field, field+" must be an array of integers.")
	}
	out := make([]int, 0, len(rawVals))
	for i, item := range rawVals {
		n, err := decodeInt(item, fmt.Sprintf("%s[%d]", field, i))
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}
