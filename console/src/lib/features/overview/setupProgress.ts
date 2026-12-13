import type { Path } from '$app/types';
import type { ManagementRoute } from '#lib/management/requirements.js';
import { allows, type Grant } from '#lib/session/authorization.js';
import type { Overview } from './api.js';

const definitions = [
  {
    label: 'Installation owner',
    description: 'Local authentication is ready.',
    href: 'settings/profile',
    viewHref: 'settings/profile'
  },
  {
    label: 'Connect a provider',
    description: 'Test the connection, discover models, then activate the provider.',
    href: 'providers/new',
    viewHref: 'providers',
    route: 'POST /api/v1/providers'
  },
  {
    label: 'Enable models',
    description: 'Enable the certified model capabilities your clients need.',
    href: 'models',
    viewHref: 'models',
    route: 'POST /api/v1/providers'
  },
  {
    label: 'Publish a route',
    description: 'Choose your model targets, simulate the route, then activate it.',
    href: 'routes/new',
    viewHref: 'routes',
    route: 'POST /api/v1/route-drafts'
  },
  {
    label: 'Create an API key',
    description: 'Create a scoped key. Its secret is shown only once.',
    href: 'keys/new',
    viewHref: 'keys',
    route: 'POST /api/v1/api-keys'
  }
] as const satisfies readonly {
  label: string;
  description: string;
  href: Path;
  viewHref: Path;
  route?: ManagementRoute;
}[];

export function setupProgress(data: Overview, grant: Grant | null) {
  const completed = [
    true,
    data.active_providers > 0,
    data.enabled_models > 0,
    data.active_routes > 0,
    data.usable_api_key
  ];
  const currentIndex = completed.findIndex((value) => !value);
  const steps = definitions.map((definition, index) => {
    const allowed = !('route' in definition) || allows(grant, definition.route);
    return {
      label: definition.label,
      description: definition.description,
      href: allowed && !completed[index] ? definition.href : definition.viewHref,
      allowed,
      complete: completed[index],
      current: index === currentIndex,
      permissionNote: allowed || completed[index] ? '' : 'Ask an owner or operator to finish setup.'
    };
  });
  return {
    completeCount: completed.filter(Boolean).length,
    complete: currentIndex === -1,
    steps,
    nextStep: steps.find((step) => !step.complete && step.allowed)
  };
}

export type SetupProgress = ReturnType<typeof setupProgress>;
