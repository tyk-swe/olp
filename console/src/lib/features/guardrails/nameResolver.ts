import type { Definition } from '#lib/domain/guardrails/api.js';
import type { Policy } from './api.js';

export type ResolvedEntity = { readonly name: string; readonly revision: number | null; readonly resolved: boolean };

export type GuardrailNameResolver = {
  resolvePolicy: (policyId: string, policyRevisionId?: string | null) => ResolvedEntity;
  resolveCheck: (guardrailId: string, revisionId?: string | null) => ResolvedEntity;
};

export function createGuardrailNameResolver(
  definitions: readonly Definition[],
  policies: readonly Policy[]
): GuardrailNameResolver {
  const definitionById = new Map<string, Definition>();
  const definitionByRevisionId = new Map<string, Definition>();
  for (const definition of definitions) {
    definitionById.set(definition.id, definition);
    if (definition.revision_id) definitionByRevisionId.set(definition.revision_id, definition);
    if (definition.active_revision_id) definitionByRevisionId.set(definition.active_revision_id, definition);
  }

  const policyById = new Map<string, Policy>();
  const policyByRevisionId = new Map<string, Policy>();
  for (const policy of policies) {
    policyById.set(policy.policy_id, policy);
    if (policy.revision_id) policyByRevisionId.set(policy.revision_id, policy);
    if (policy.active_revision_id) policyByRevisionId.set(policy.active_revision_id, policy);
  }

  return {
    resolvePolicy(policyId: string, policyRevisionId?: string | null): ResolvedEntity {
      const policy =
        (policyRevisionId ? policyByRevisionId.get(policyRevisionId) : undefined) ?? policyById.get(policyId);
      if (!policy) {
        return { name: 'Restricted policy', revision: null, resolved: false };
      }
      const revision = !policyRevisionId || policy.revision_id === policyRevisionId ? (policy.revision ?? null) : null;
      return { name: policy.name, revision, resolved: true };
    },

    resolveCheck(guardrailId: string, revisionId?: string | null): ResolvedEntity {
      const definition =
        (revisionId ? definitionByRevisionId.get(revisionId) : undefined) ?? definitionById.get(guardrailId);
      if (!definition) {
        return { name: 'Restricted check', revision: null, resolved: false };
      }
      const revision = !revisionId || definition.revision_id === revisionId ? (definition.revision ?? null) : null;
      return { name: definition.name, revision, resolved: true };
    }
  };
}
