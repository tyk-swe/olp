package identity

import (
	"maps"
	"reflect"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/promotion"
)

func configOf(issuer contract.ConfigurationWorkloadIssuer, projectID func(string) (string, error)) (workload.Config, error) {
	mappings, err := promotion.TryMap(issuer.Mappings, func(m contract.ConfigurationWorkloadMapping) (workload.Mapping, error) {
		id, err := projectID(m.Project)
		if err != nil {
			return workload.Mapping{}, err
		}
		mapping, err := promotion.ConvertContract[workload.Mapping](m)
		if err != nil {
			return workload.Mapping{}, err
		}
		mapping.ProjectID = id
		return mapping, nil
	})
	if err != nil {
		return workload.Config{}, err
	}
	return workload.Config{
		Name:               issuer.Name,
		Issuer:             issuer.Issuer,
		JWKSURL:            issuer.JwksUrl,
		Enabled:            issuer.Enabled,
		Audiences:          issuer.Audiences,
		Algorithms:         promotion.Map(issuer.Algorithms, func(a contract.ConfigurationWorkloadIssuerAlgorithms) string { return string(a) }),
		MaxLifetimeSeconds: int64(issuer.MaxLifetimeSeconds),
		DisabledKeyIDs:     issuer.DisabledKeyIds,
		Mappings:           mappings,
	}, nil
}

func entryOf(config workload.Config, directory promotion.Directory) (contract.ConfigurationWorkloadIssuer, error) {
	mappings, err := promotion.TryMap(config.Mappings, func(m workload.Mapping) (contract.ConfigurationWorkloadMapping, error) {
		return mappingEntry(m, directory)
	})
	if err != nil {
		return contract.ConfigurationWorkloadIssuer{}, err
	}
	return contract.ConfigurationWorkloadIssuer{
		Algorithms: promotion.Map(config.Algorithms, func(a string) contract.ConfigurationWorkloadIssuerAlgorithms {
			return contract.ConfigurationWorkloadIssuerAlgorithms(a)
		}),
		Audiences:          config.Audiences,
		DisabledKeyIds:     config.DisabledKeyIDs,
		Enabled:            config.Enabled,
		Issuer:             config.Issuer,
		JwksUrl:            config.JWKSURL,
		Mappings:           mappings,
		MaxLifetimeSeconds: int(config.MaxLifetimeSeconds),
		Name:               config.Name,
	}, nil
}

func mappingEntry(m workload.Mapping, directory promotion.Directory) (contract.ConfigurationWorkloadMapping, error) {
	name, ok := directory.Name(m.ProjectID)
	if !ok {
		return contract.ConfigurationWorkloadMapping{}, problem.Invalid("workload_issuers", "A workload mapping project is no longer available.")
	}
	entry, err := promotion.Convert[contract.ConfigurationWorkloadMapping](m)
	if err != nil {
		return contract.ConfigurationWorkloadMapping{}, err
	}
	entry.Project = name
	return entry, nil
}

func sameConfig(a, b workload.Config) bool {
	return reflect.DeepEqual(normalizeConfig(a), normalizeConfig(b))
}

func normalizeConfig(c workload.Config) workload.Config {
	return workload.Config{
		Name:               c.Name,
		Issuer:             c.Issuer,
		JWKSURL:            c.JWKSURL,
		Enabled:            c.Enabled,
		Audiences:          ptr.NonNil(c.Audiences),
		Algorithms:         ptr.NonNil(c.Algorithms),
		MaxLifetimeSeconds: c.MaxLifetimeSeconds,
		DisabledKeyIDs:     ptr.NonNil(c.DisabledKeyIDs),
		Mappings:           promotion.Map(c.Mappings, normalizeMapping),
	}
}

func normalizeMapping(m workload.Mapping) workload.Mapping {
	return workload.Mapping{
		AgentPrincipal:     m.AgentPrincipal,
		Name:               m.Name,
		Match:              ptr.NonNilMap(maps.Clone(m.Match)),
		ProjectID:          m.ProjectID,
		LimitTemplate:      m.LimitTemplate,
		RouteGroups:        ptr.NonNil(m.RouteGroups),
		AllowedToolsets:    ptr.NonNil(m.AllowedToolsets),
		AllowedAgents:      ptr.NonNil(m.AllowedAgents),
		Scopes:             ptr.NonNil(m.Scopes),
		EndUserClaim:       m.EndUserClaim,
		AllowProviderState: m.AllowProviderState,
	}
}

func declaredProjects(projects []contract.ConfigurationProjectEntry) map[string]contract.ConfigurationProjectEntry {
	return promotion.Associate(projects, func(entry contract.ConfigurationProjectEntry) (string, contract.ConfigurationProjectEntry) {
		return promotion.Fold(entry.Name), entry
	})
}
