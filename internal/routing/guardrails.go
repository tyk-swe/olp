package routing

import (
	"fmt"

	"github.com/tyk-swe/olp/internal/guardrails"
)

func (s *Snapshot) compileGuardrails() error {
	if s.Guardrails == nil {
		return nil
	}
	index, err := s.Guardrails.Compile()
	if err != nil {
		return err
	}
	s.artifacts.guardrailIndex = index
	routes := map[string]guardrails.Engines{}
	for slug, route := range s.Routes {
		engines, err := index.Engines(guardrails.Boundary{ProjectID: guardrails.ProjectOf(route.ProjectID), RouteID: route.ID})
		if err != nil {
			return err
		}
		if err := engines.ValidateRoute(route.Fidelity.Strict(), route.OverallTimeout); err != nil {
			return fmt.Errorf("route %q guardrails: %w", slug, err)
		}
		if route.IsPassthrough() && !engines.Empty() {
			return &Refusal{Code: "passthrough_conflict", Message: "A pass-through route cannot carry guardrails."}
		}
		routes[slug] = engines
	}
	toolsets := map[string]string{}
	for _, revision := range s.AgentPublications {
		if revision.Kind == "toolset" {
			toolsets[revision.PublicationID] = revision.ProjectID
		}
	}
	tools := map[string]guardrails.Engines{}
	for toolset, project := range toolsets {
		engines, err := index.Engines(guardrails.Boundary{ProjectID: project, ToolsetID: toolset})
		if err != nil {
			return fmt.Errorf("toolset %q guardrails: %w", toolset, err)
		}
		tools[toolset] = engines
	}
	s.artifacts.guardrailEngines, s.artifacts.toolGuardrailEngines = routes, tools
	return nil
}

func (s *Snapshot) GuardrailEngine(slug, key string) *guardrails.Engine {
	if s == nil || s.Guardrails == nil {
		return nil
	}
	return s.artifacts.guardrailEngines[slug].ForKey(key)
}

func (s *Snapshot) ToolGuardrailEngine(toolsetID, key string) *guardrails.Engine {
	if s == nil || s.Guardrails == nil {
		return nil
	}
	return s.artifacts.toolGuardrailEngines[toolsetID].ForKey(key)
}

func (s *Snapshot) GuardrailDependencies() ([]guardrails.CredentialRef, []string) {
	return s.artifacts.guardrailIndex.Dependencies()
}
