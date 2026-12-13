package admin

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/agents"
	"github.com/tyk-swe/olp/internal/promotion/code"
	"github.com/tyk-swe/olp/internal/promotion/guardrail"
	"github.com/tyk-swe/olp/internal/promotion/identity"
	"github.com/tyk-swe/olp/internal/promotion/install"
	"github.com/tyk-swe/olp/internal/promotion/mcp"
	"github.com/tyk-swe/olp/internal/promotion/org"
	"github.com/tyk-swe/olp/internal/promotion/pricing"
	"github.com/tyk-swe/olp/internal/promotion/project"
	"github.com/tyk-swe/olp/internal/promotion/provider"
	promoretrieval "github.com/tyk-swe/olp/internal/promotion/retrieval"
	"github.com/tyk-swe/olp/internal/promotion/route"
	"github.com/tyk-swe/olp/internal/promotion/sink"
)

type sections struct {
	draftVersions map[string]string
	installation  install.Settings
	organizations []org.Organization
	projects      []project.Project
	identity      identity.Desired
	providers     []provider.Entry
	routes        route.Desired
	pricing       pricing.Desired
	sinks         []sink.Sink
	guardrails    guardrail.Section
	servers       []mcp.Server
	retrieval     promoretrieval.Desired
	publications  []agents.Publication
	code          code.Desired
}

func (s *API) parse(document contract.ConfigurationDocument, declared *contract.ConfigurationCodeBindings) (sections, error) {
	names := promotion.NamesOf(document)
	settings, err := install.Parse(document)
	if err != nil {
		return sections{}, err
	}
	organizations, err := org.Parse(document)
	if err != nil {
		return sections{}, err
	}
	projects, err := project.Parse(document)
	if err != nil {
		return sections{}, err
	}
	identities, err := identity.Parse(document)
	if err != nil {
		return sections{}, err
	}
	providers, err := provider.ParseAll(document.Providers, names, s.providers)
	if err != nil {
		return sections{}, err
	}
	routes, err := route.Parse(document)
	if err != nil {
		return sections{}, err
	}
	prices, err := pricing.Parse(document)
	if err != nil {
		return sections{}, err
	}
	sinks, err := sink.Parse(document, s.egress)
	if err != nil {
		return sections{}, err
	}
	guardrails, err := guardrail.Parse(document)
	if err != nil {
		return sections{}, err
	}
	servers, err := mcp.Parse(document, s.egress)
	if err != nil {
		return sections{}, err
	}
	retrieval, err := promoretrieval.Parse(document, names)
	if err != nil {
		return sections{}, err
	}
	publications, err := agents.Parse(document, s.egress)
	if err != nil {
		return sections{}, err
	}
	codes, err := code.Parse(document.Code, declared, names, s.providers)
	if err != nil {
		return sections{}, err
	}
	return sections{
		installation:  settings,
		organizations: organizations,
		projects:      projects,
		identity:      identities,
		providers:     providers,
		routes:        routes,
		pricing:       prices,
		sinks:         sinks,
		guardrails:    guardrails,
		servers:       servers,
		retrieval:     retrieval,
		publications:  publications,
		code:          codes,
	}, nil
}

func read(ctx context.Context, q database.Queryer) (sections, error) {
	directory, err := project.ReadDirectory(ctx, q)
	if err != nil {
		return sections{}, err
	}
	return readSections(ctx, q, directory)
}

func readSections(ctx context.Context, q database.Queryer, directory promotion.Directory) (sections, error) {
	settings, err := install.Read(ctx, q)
	if err != nil {
		return sections{}, err
	}
	organizations, err := org.Read(ctx, q)
	if err != nil {
		return sections{}, err
	}
	projects, err := project.Read(ctx, q)
	if err != nil {
		return sections{}, err
	}
	identities, err := identity.Read(ctx, q, directory)
	if err != nil {
		return sections{}, err
	}
	providers, err := provider.Read(ctx, q)
	if err != nil {
		return sections{}, err
	}
	routes, err := route.Read(ctx, q, directory)
	if err != nil {
		return sections{}, err
	}
	prices, err := pricing.Read(ctx, q)
	if err != nil {
		return sections{}, err
	}
	sinks, err := sink.Read(ctx, q)
	if err != nil {
		return sections{}, err
	}
	guardrails, err := guardrail.Read(ctx, q, directory)
	if err != nil {
		return sections{}, err
	}
	servers, err := mcp.Read(ctx, q, directory)
	if err != nil {
		return sections{}, err
	}
	retrieval, err := promoretrieval.Read(ctx, q, directory)
	if err != nil {
		return sections{}, err
	}
	publications, err := agents.Read(ctx, q, directory)
	if err != nil {
		return sections{}, err
	}
	codes, err := code.Read(ctx, q)
	if err != nil {
		return sections{}, err
	}
	return sections{
		installation:  settings,
		organizations: organizations,
		projects:      projects.Projects(),
		identity:      identities,
		providers:     providers,
		routes:        route.Desired{Configuration: routes.Configuration},
		draftVersions: routes.DraftVersions(),
		pricing:       prices,
		sinks:         sinks,
		guardrails:    guardrails,
		servers:       servers,
		retrieval:     promoretrieval.Desired{Bindings: retrieval},
		publications:  publications,
		code:          code.Desired{Code: codes},
	}, nil
}

func (s sections) render(exportedAt *time.Time) (contract.ConfigurationDocument, error) {
	settings, err := install.Render(s.installation)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	organizations, err := org.Render(s.organizations)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	projects, err := project.Render(s.projects)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	providers, err := provider.Render(s.providers)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	routes, templates, err := route.Render(s.routes.Configuration)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	guardrails, err := guardrail.Render(s.guardrails)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	publications, err := agents.Render(s.publications)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	codes, err := code.Render(s.code.Code)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	identities, err := identity.Render(s.identity)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	mcpServers, err := mcp.Render(s.servers)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	prices, err := pricing.Render(s.pricing)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	retrieval, err := promoretrieval.Render(s.retrieval.Bindings)
	if err != nil {
		return contract.ConfigurationDocument{}, err
	}
	return contract.ConfigurationDocument{
		ApiVersion:           contract.ConfigurationDocumentApiVersionOpenllmproxyDevconfigv2,
		ExportedAt:           exportedAt,
		BudgetTimeZone:       settings.BudgetTimeZone,
		InstallationBudget:   settings.InstallationBudget,
		RequireLocalMfa:      settings.RequireLocalMfa,
		Organizations:        organizations,
		Projects:             projects,
		Saml:                 identities.Saml,
		ScimGroupMappings:    identities.ScimGroupMappings,
		WorkloadIssuers:      identities.WorkloadIssuers,
		Providers:            providers,
		Routes:               routes,
		Templates:            templates,
		Pricing:              prices.Pricing,
		Discounts:            prices.Discounts,
		RateCards:            prices.RateCards,
		Sinks:                sink.Render(s.sinks),
		Guardrails:           guardrails.Guardrails,
		GuardrailPolicies:    guardrails.GuardrailPolicies,
		GuardrailAttachments: guardrails.GuardrailAttachments,
		McpServers:           mcpServers,
		RetrievalBindings:    retrieval,
		AgentPublications:    publications,
		Code:                 codes,
	}, nil
}
