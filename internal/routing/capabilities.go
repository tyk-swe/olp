package routing

import (
	"slices"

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
		for _, c := range provider.Capabilities {
			if c.Model == target.ProviderModel && slices.Contains(route.Operations, c.Operation) {
				certified[c.Operation] = true
			}
		}
		enabled = append(enabled, certified)
		if len(certified) == 0 {
			continue
		}
		metadata, _ := provider.Metadata(target.ProviderModel)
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
	return result
}

func intersectMetadataStrings(considered []ModelMetadata, fact func(ModelMetadata) ([]string, bool)) ([]string, bool) {
	var common []string
	for i, metadata := range considered {
		values, known := fact(metadata)
		if !known {
			return nil, false
		}
		sorted := slices.Clone(values)
		slices.Sort(sorted)
		sorted = slices.Compact(sorted)
		if i == 0 {
			common = sorted
			continue
		}
		common = slices.DeleteFunc(common, func(value string) bool { return !slices.Contains(sorted, value) })
	}
	if len(considered) == 0 {
		return nil, false
	}
	return common, true
}
