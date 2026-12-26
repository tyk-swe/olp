import type { Path } from '$app/types';
import type { ManagementRoute } from '#lib/management/requirements.js';
import { allows, type Grant } from '#lib/session/authorization.js';
import type { Overview } from './api.js';

const definitions = [
  {
    label: 'Connect a provider',
    href: 'providers/new',
    viewHref: 'providers',
    route: 'POST /api/v1/providers',
    description: ''
  },
  { label: 'Create a route', href: 'routes/new', viewHref: 'routes', route: 'POST /api/v1/routes', description: '' },
  {
    label: 'Create an API key',
    href: 'keys/new',
    viewHref: 'keys',
    route: 'POST /api/v1/api-keys',
    description: 'Issue a proxy key to authenticate requests to your active route.'
  },
  {
    label: 'Send a test request',
    href: 'playground',
    viewHref: 'playground',
    route: 'POST /api/v1/playground',
    description: 'Verify your route and gateway end to end in Playground.'
  }
] as const satisfies readonly {
  label: string;
  href: Path;
  viewHref: Path;
  route: ManagementRoute;
  description: string;
}[];

export type SetupProgressOptions = { verifiedRequest?: boolean };

export function setupProgress(data: Overview, grant: Grant | null, options: SetupProgressOptions = {}) {
  const completed = [
    data.active_providers > 0 && data.enabled_models > 0,
    data.active_routes > 0,
    data.usable_api_key,
    Boolean(options.verifiedRequest)
  ];
  const currentIndex = completed.findIndex((value) => !value);
  const steps = definitions.map((definition, index) => {
    const allowed = allows(grant, definition.route);
    return {
      label: definition.label,
      href: allowed && !completed[index] ? definition.href : definition.viewHref,
      description: definition.description,
      allowed,
      complete: completed[index],
      current: index === currentIndex,
      permissionNote: allowed || completed[index] ? '' : 'Ask an owner or operator to finish setup.'
    };
  });
  return {
    completeCount: completed.filter(Boolean).length,
    complete: currentIndex === -1,
    canImportLiteLLM: allows(grant, 'POST /api/v1/configuration/import/litellm'),
    canImportPortkey: allows(grant, 'POST /api/v1/configuration/import/portkey'),
    steps,
    nextStep: steps.find((step) => !step.complete && step.allowed)
  };
}

export type SetupProgress = ReturnType<typeof setupProgress>;
