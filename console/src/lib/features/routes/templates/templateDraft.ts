import { parseJsonObject } from '#lib/editing/json.js';
import { validated } from '#lib/editing/validation.js';
import type { RoutingPolicy } from '#lib/features/routes/routing/policyApi.js';
import type { RouteTemplate, TemplateInput } from './templateApi.js';
import type { FidelityMode } from '#lib/features/routes/drafts/routeFidelity.js';

export type TemplateDraft = {
  name: string;
  project: string;
  selector: string;
  filter: string;
  slug: string;
  timeout: number;
  attempts: number;
  fidelity: FidelityMode;
  policy: string;
  publish: boolean;
};

export type TemplateField = Exclude<keyof TemplateDraft, 'publish'>;

export const templateServerFields: Readonly<Record<string, TemplateField>> = {
  name: 'name',
  project_id: 'project',
  provider_selector: 'selector',
  model_filter: 'filter',
  slug_pattern: 'slug',
  overall_timeout_ms: 'timeout',
  max_attempts: 'attempts',
  fidelity: 'fidelity',
  allowed_strategies: 'policy',
  constraints: 'policy',
  defaults: 'policy'
};

export function templateDraft(saved: RouteTemplate | null): TemplateDraft {
  return {
    name: saved?.name ?? '',
    project: saved?.project_id ?? '',
    selector: saved?.provider_selector ?? '',
    filter: saved?.model_filter ?? '*',
    slug: saved?.slug_pattern ?? '{model}',
    timeout: saved?.overall_timeout_ms ?? 60000,
    attempts: saved?.max_attempts ?? 2,
    fidelity: saved?.fidelity.mode ?? 'strict',
    policy: saved?.routing_policy ? JSON.stringify(saved.routing_policy, null, 2) : '',
    publish: saved?.auto_publish ?? false
  };
}

const templateNamePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;

export function validateTemplate(draft: TemplateDraft) {
  const name = draft.name.trim();
  const selector = draft.selector.trim();
  const filter = draft.filter.trim();
  const slug = draft.slug.trim();
  const policy = draft.policy.trim() ? parseJsonObject(draft.policy) : null;
  return validated<TemplateInput, TemplateField>(
    {
      name: templateNamePattern.test(name)
        ? undefined
        : 'Use 1–63 letters, digits, dots, underscores, or hyphens, starting with a letter or digit.',
      selector: selector ? undefined : 'Enter a provider selector.',
      filter: filter ? undefined : 'Enter a model filter.',
      slug: slug ? undefined : 'Enter a route slug pattern.',
      policy: draft.policy.trim() && !policy ? 'Routing policy must be a JSON object' : undefined
    },
    () => ({
      name,
      project_id: draft.project || null,
      provider_selector: selector,
      model_filter: filter,
      slug_pattern: slug,
      overall_timeout_ms: draft.timeout,
      max_attempts: draft.attempts,
      fidelity: { mode: draft.fidelity },
      routing_policy: policy as RoutingPolicy | null,
      auto_publish: draft.publish
    })
  );
}
