package routing

import (
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/limits"
)

type WorkflowCapabilityTool struct {
	ToolsetID      string  `json:"toolset_id"`
	RevisionID     string  `json:"revision_id"`
	Alias          string  `json:"alias"`
	Name           string  `json:"name"`
	Classification string  `json:"classification"`
	UnitPrice      *string `json:"unit_price"`
}

type WorkflowCapability struct {
	Enabled                bool                     `json:"enabled"`
	DefaultToolsetsAllowed bool                     `json:"default_toolsets_allowed"`
	Limits                 limits.WorkflowBounds    `json:"limits"`
	CertifiedModes         []string                 `json:"certified_modes"`
	Tools                  []WorkflowCapabilityTool `json:"tools"`
}

type RouteCapabilities struct {
	Operations          []string          `json:"operations"`
	OperationSupport    map[string]string `json:"operation_support"`
	InputModalities     []string          `json:"input_modalities"`
	OutputModalities    []string          `json:"output_modalities"`
	ContextLength       *int64            `json:"context_length"`
	MaxOutputTokens     *int64            `json:"max_output_tokens"`
	SupportedParameters *[]string         `json:"supported_parameters"`
	Unknown             []string          `json:"unknown"`
}

func (c RouteCapabilities) clone() RouteCapabilities {
	var supportedParameters *[]string
	if c.SupportedParameters != nil {
		copied := slices.Clone(*c.SupportedParameters)
		supportedParameters = &copied
	}
	return RouteCapabilities{
		Operations:          slices.Clone(c.Operations),
		OperationSupport:    maps.Clone(c.OperationSupport),
		InputModalities:     slices.Clone(c.InputModalities),
		OutputModalities:    slices.Clone(c.OutputModalities),
		ContextLength:       ptr.Clone(c.ContextLength),
		MaxOutputTokens:     ptr.Clone(c.MaxOutputTokens),
		SupportedParameters: supportedParameters,
		Unknown:             slices.Clone(c.Unknown),
	}
}

// An installation route has no project, distinct from any project ID.
type routeScope struct {
	project string
	scoped  bool
}

func scopeForProject(project *string) routeScope {
	if project == nil {
		return routeScope{}
	}
	return routeScope{project: *project, scoped: true}
}

func (s *Snapshot) compileRouteArtifacts() {
	slugs := make([]string, 0, len(s.Routes))
	caps := make(map[string]RouteCapabilities, len(s.Routes))
	wildcards := make(map[string]string)
	for slug, route := range s.Routes {
		slugs = append(slugs, slug)
		caps[slug] = EffectiveCapabilities(s, route)
		if prefix, ok := ids.WildcardRoutePrefix(slug); ok {
			wildcards[prefix] = slug
		}
	}
	slices.Sort(slugs)
	s.artifacts.routeSlugs = slugs
	s.artifacts.routesByScope = make(map[routeScope][]string)
	for _, slug := range slugs {
		scope := scopeForProject(s.Routes[slug].ProjectID)
		s.artifacts.routesByScope[scope] = append(s.artifacts.routesByScope[scope], slug)
	}
	s.artifacts.wildcardByPrefix = wildcards
	s.artifacts.routeCapabilities = caps
}

func EffectiveCapabilities(snapshot selectionSource, route Route) RouteCapabilities {
	operations := slices.Clone(route.Operations)
	slices.Sort(operations)
	enabled, considered := collectRouteTargetCapabilities(snapshot, route)
	capabilities := RouteCapabilities{
		Operations:       operations,
		OperationSupport: summarizeOperationSupport(operations, enabled, route.IsPassthrough()),
	}
	unknown := []string{}
	capabilities.ContextLength = minimumMetadataInt(considered, "context_length", &unknown, func(m ModelMetadata) *int64 { return m.ContextLength })
	capabilities.MaxOutputTokens = minimumMetadataInt(considered, "max_output_tokens", &unknown, func(m ModelMetadata) *int64 { return m.MaxOutputTokens })
	if values, ok := intersectMetadataStrings(considered, func(m ModelMetadata) ([]string, bool) {
		return m.InputModalities, len(m.InputModalities) > 0
	}); ok {
		capabilities.InputModalities = values
	} else {
		capabilities.InputModalities = []string{}
		unknown = append(unknown, "input_modalities")
	}
	if values, ok := intersectMetadataStrings(considered, func(m ModelMetadata) ([]string, bool) {
		return m.OutputModalities, len(m.OutputModalities) > 0
	}); ok {
		capabilities.OutputModalities = values
	} else {
		capabilities.OutputModalities = []string{}
		unknown = append(unknown, "output_modalities")
	}
	if values, ok := intersectMetadataStrings(considered, func(m ModelMetadata) ([]string, bool) {
		if m.SupportedParameters == nil {
			return nil, false
		}
		return *m.SupportedParameters, true
	}); ok {
		capabilities.SupportedParameters = &values
	}
	if capabilities.SupportedParameters == nil {
		unknown = append(unknown, "supported_parameters")
	}
	slices.Sort(unknown)
	capabilities.Unknown = unknown
	return capabilities
}

func collectRouteTargetCapabilities(snapshot selectionSource, route Route) ([]map[string]bool, []ModelMetadata) {
	var enabled []map[string]bool
	var considered []ModelMetadata
	for _, target := range route.Targets {
		provider, ok := snapshot.lookupProvider(target.ProviderID)
		if !ok || !provider.Enabled {
			continue
		}
		certified := map[string]bool{}
		if provider.modelOps != nil {
			if ops := provider.modelOps[target.ProviderModel]; len(ops) > 0 {
				for _, op := range route.Operations {
					if _, exists := ops[op]; exists {
						certified[op] = true
					}
				}
			}
		} else {
			for _, c := range provider.Capabilities {
				if c.Model == target.ProviderModel && slices.Contains(route.Operations, c.Operation) {
					certified[c.Operation] = true
				}
			}
		}
		enabled = append(enabled, certified)
		if len(certified) == 0 {
			continue
		}
		metadata, _ := provider.lookupMetadata(target.ProviderModel)
		considered = append(considered, metadata)
	}
	return enabled, considered
}

func summarizeOperationSupport(operations []string, enabled []map[string]bool, passthrough bool) map[string]string {
	support := make(map[string]string, len(operations))
	for _, operation := range operations {
		status := "unknown"
		if len(enabled) > 0 {
			count := 0
			for _, certified := range enabled {
				if certified[operation] {
					count++
				}
			}
			switch count {
			case len(enabled):
				status = "guaranteed"
			case 0:
			default:
				status = "target_dependent"
			}
		}
		support[operation] = status
	}
	if passthrough {
		support[PassthroughOperation] = "uncertified"
	}
	return support
}

func minimumMetadataInt(considered []ModelMetadata, name string, unknown *[]string, fact func(ModelMetadata) *int64) *int64 {
	var result *int64
	for _, metadata := range considered {
		value := fact(metadata)
		if value == nil {
			*unknown = append(*unknown, name)
			return nil
		}
		if result == nil || *value < *result {
			result = value
		}
	}
	if len(considered) == 0 {
		*unknown = append(*unknown, name)
	}
	return ptr.Clone(result)
}

func intersectMetadataStrings(considered []ModelMetadata, fact func(ModelMetadata) ([]string, bool)) ([]string, bool) {
	if len(considered) == 0 {
		return nil, false
	}
	first, known := fact(considered[0])
	if !known {
		return nil, false
	}
	if len(considered) == 1 {
		common := slices.Clone(first)
		if common == nil {
			common = []string{}
		}
		slices.Sort(common)
		return slices.Compact(common), true
	}
	common := make(map[string]struct{}, len(first))
	for _, v := range first {
		common[v] = struct{}{}
	}
	for _, metadata := range considered[1:] {
		values, ok := fact(metadata)
		if !ok {
			return nil, false
		}
		if len(common) == 0 {
			continue
		}
		next := make(map[string]struct{}, min(len(common), len(values)))
		for _, v := range values {
			if _, exists := common[v]; exists {
				next[v] = struct{}{}
			}
		}
		common = next
	}
	result := make([]string, 0, len(common))
	for v := range common {
		result = append(result, v)
	}
	slices.Sort(result)
	return result, true
}
