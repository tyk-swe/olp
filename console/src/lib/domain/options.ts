import { queryOptions } from '@tanstack/svelte-query';
import { apiKeyQueries, type ApiKey } from '#lib/domain/api-keys/api.js';
import { budgetGroupOptions } from '#lib/domain/budget-groups/api.js';
import { entityOptions, namedOptions } from '#lib/domain/entityQuery.js';
import { organizationOptions } from '#lib/domain/organizations/api.js';
import { projectOptions } from '#lib/domain/projects/api.js';
import { providerOptions } from '#lib/domain/providers/api.js';
import { publicationQueries, type PublicationKind, type PublicationSummary } from '#lib/domain/publications/api.js';
import { routeQueries, type ActiveRoute } from '#lib/domain/routes/api.js';
import { personOptions } from '#lib/domain/users/api.js';
import { collectAll } from '#lib/management/pagination.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

export {
  entityOptions,
  namedOptions,
  providerOptions,
  projectOptions,
  budgetGroupOptions,
  organizationOptions,
  personOptions
};

const publicationRoutes: Record<PublicationKind, ManagementRoute> = {
  toolsets: 'GET /api/v1/toolsets',
  agents: 'GET /api/v1/agents',
  prompts: 'GET /api/v1/prompts'
};

export const routeSlugOptions = () =>
  entityOptions(routeQueries.all, 'GET /api/v1/routes', (route: ActiveRoute) => ({
    value: route.slug,
    label: route.slug,
    detail: route.project_name ?? (route.project_id ? route.project_id.slice(0, 8) : undefined)
  }));

export const routeIdOptions = () =>
  entityOptions(routeQueries.all, 'GET /api/v1/routes', (route: ActiveRoute) => ({
    value: route.id,
    label: route.slug,
    detail: route.project_name ?? route.id.slice(0, 8)
  }));

export const routeRevisionOptions = () =>
  entityOptions(routeQueries.all, 'GET /api/v1/routes', (route: ActiveRoute) => ({
    value: route.latest_revision.id,
    label: `${route.slug} · Rev ${route.latest_revision.revision}`,
    detail: route.latest_revision.id.slice(0, 8)
  }));

export const apiKeyOptions = () =>
  entityOptions(apiKeyQueries.all, 'GET /api/v1/api-keys', (key: ApiKey) => ({
    value: key.id,
    label: key.name,
    detail: key.project_name ?? key.id.slice(0, 8)
  }));

export const publicationOptions = (kind: PublicationKind) =>
  entityOptions(
    () => publicationQueries.list(kind),
    publicationRoutes[kind],
    (publication: PublicationSummary) => ({
      value: publication.id,
      label: publication.name,
      detail: publication.retired ? 'retired' : publication.id.slice(0, 8)
    })
  );

export const toolsetOptions = () => publicationOptions('toolsets');
export const agentPublicationOptions = () => publicationOptions('agents');
export const promptPublicationOptions = () => publicationOptions('prompts');

export const toolsetRevisionOptions = () => {
  const query = entityOptions(
    () => publicationQueries.list('toolsets'),
    'GET /api/v1/toolsets',
    (publication: PublicationSummary) => ({
      value: publication.revision_id ?? '',
      label: publication.name,
      detail: publication.revision_id ? publication.revision_id.slice(0, 8) : 'unpublished'
    })
  );
  return {
    get data() {
      return query.data?.filter((option) => option.value.length > 0);
    },
    get isError() {
      return query.isError;
    },
    get isEnabled() {
      return query.isEnabled;
    },
    get isPending() {
      return query.isPending;
    },
    get error() {
      return query.error;
    },
    refetch: () => query.refetch()
  };
};

type PricingRevision = components['schemas']['PricingRevisionResponse'];

const pricingRevisionListQuery = () =>
  queryOptions({
    queryKey: ['pricing', 'revisions', 'all'] as const,
    queryFn: ({ signal }): Promise<PricingRevision[]> =>
      collectAll((query) => apiClient.GET('/api/v1/pricing/revisions', { params: { query }, signal }))
  });

export const pricingRevisionOptions = () =>
  entityOptions(pricingRevisionListQuery, 'GET /api/v1/pricing/revisions', (revision: PricingRevision) => ({
    value: revision.id,
    label: `Revision ${revision.revision}`,
    detail: revision.source_name ?? revision.id.slice(0, 8)
  }));
