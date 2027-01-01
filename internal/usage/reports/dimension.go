package reports

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

type Dimension string

const (
	DimensionRoute              Dimension = "route"
	DimensionProvider           Dimension = "provider"
	DimensionModel              Dimension = "model"
	DimensionAPIKey             Dimension = "api_key"
	DimensionOperation          Dimension = "operation"
	DimensionAttribution        Dimension = "attribution"
	DimensionEndUser            Dimension = "end_user"
	DimensionProject            Dimension = "project"
	DimensionSession            Dimension = "session"
	DimensionModelFamily        Dimension = "model_family"
	DimensionEstimateProvenance Dimension = "estimate_provenance"
)

const modelFamilyExpression = "COALESCE(NULLIF(model_family, ''), 'unknown')"

// dimensionExpressions leaves attribution empty because its key is a bound
// parameter of each query.
var dimensionExpressions = map[Dimension]string{
	DimensionRoute:              "route_slug",
	DimensionProvider:           "COALESCE(provider_id::text, 'unconfigured')",
	DimensionModel:              "upstream_model",
	DimensionEndUser:            "COALESCE(NULLIF(end_user_digest, ''), 'unidentified')",
	DimensionProject:            projectDimensionExpression,
	DimensionSession:            sessionDimensionExpression,
	DimensionAPIKey:             "COALESCE(api_key_id::text, 'system')",
	DimensionOperation:          "operation",
	DimensionModelFamily:        modelFamilyExpression,
	DimensionEstimateProvenance: "COALESCE(NULLIF(estimate_provenance, ''), 'none')",
	DimensionAttribution:        "",
}

func ParseDimension(raw string, f Filters) (Dimension, error) {
	if raw == "" {
		return DimensionRoute, nil
	}
	dimension := Dimension(raw)
	if _, known := dimensionExpressions[dimension]; !known {
		return "", problem.Fail(http.StatusBadRequest, "invalid_dimension",
			"Dimension must be route, provider, model, model_family, estimate_provenance, api_key, end_user, project, session, operation, or attribution.")
	}
	if dimension == DimensionAttribution && f.attributionBreakdownKey() == nil {
		return "", problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution breakdown requires the attribution_key filter.")
	}
	return dimension, nil
}

func dimensionScope(dimension Dimension, f Filters) countScope {
	switch {
	case dimension == DimensionProvider && f.Model == nil:
		return scopeProvider
	case dimension == DimensionModel && f.ProviderID == nil:
		return scopeModel
	case dimension == DimensionProvider || dimension == DimensionModel:
		return scopeTarget
	default:
		return scopeFor(f)
	}
}

// Granularity is a time series bucket size, spelled as date_trunc spells it.
type Granularity string

const (
	GranularityHour Granularity = "hour"
	GranularityDay  Granularity = "day"
)

func ParseGranularity(raw string) (Granularity, error) {
	switch granularity := Granularity(raw); granularity {
	case GranularityHour, GranularityDay:
		return granularity, nil
	default:
		return "", problem.Fail(http.StatusBadRequest, "invalid_granularity", "Granularity must be hour or day.")
	}
}

// ProjectScope is the set of projects a report may read. The zero value reads
// none, so forgetting to set one cannot widen a report.
type ProjectScope struct {
	all bool
	ids []string
}

func AllProjects() ProjectScope               { return ProjectScope{all: true} }
func OnlyProjects(ids ...string) ProjectScope { return ProjectScope{ids: ids} }

const sessionDimensionExpression = `COALESCE(NULLIF(attribution->>'session',''),'unidentified')`

const projectDimensionExpression = `COALESCE((SELECT k.project_id::text FROM olp.api_keys k WHERE k.id=report_rows.api_key_id),
 (SELECT rt.project_id::text FROM olp.routes rt WHERE rt.slug=report_rows.route_slug),'unassigned')`

const requestProjectExpression = `COALESCE((SELECT k.project_id FROM olp.api_keys k WHERE k.id=r.api_key_id),
 (SELECT rt.project_id FROM olp.routes rt WHERE rt.slug=r.route_slug))`
