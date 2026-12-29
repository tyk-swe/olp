import type { EntityOption, EntitySource, EntitySourceParams } from '#lib/components/entityOptions.js';
import { apiKeyKeys, listApiKeyPage, type ApiKey } from '#lib/domain/api-keys/api.js';
import { budgetGroupOptions } from '#lib/domain/budget-groups/api.js';
import { entityOptions, namedOptions, paginatedEntityOptions } from '#lib/domain/entityQuery.js';
import { guardrailQueries, type Definition as GuardrailDefinition } from '#lib/domain/guardrails/api.js';
import { organizationOptions } from '#lib/domain/organizations/api.js';
import {
  getProjectLimitTemplates,
  getProjectRouteGroups,
  projectKeys,
  projectOptions
} from '#lib/domain/projects/api.js';
import {
  listProviderModelInventoryPage,
  providerKeys,
  providerOptions,
  providerQueries,
  type ProviderModelInventory,
  type ProviderVendor
} from '#lib/domain/providers/api.js';
import {
  listPublicationPage,
  publicationKeys,
  type PublicationKind,
  type PublicationSummary
} from '#lib/domain/publications/api.js';
import { listRoutePage, routeKeys, type ActiveRoute } from '#lib/domain/routes/api.js';
import { personOptions } from '#lib/domain/users/api.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { PICKER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

export {
  entityOptions,
  namedOptions,
  paginatedEntityOptions,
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

export const routeSlugOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: (search) => [...routeKeys.lists, 'picker', 'slug', search] as const,
      queryFn: ({ cursor, search, signal }) =>
        listRoutePage(cursor, signal, { q: search || undefined }, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/routes',
      format: (route: ActiveRoute) => ({
        value: route.slug,
        label: route.slug,
        detail: route.project_name ?? (route.project_id ? route.project_id.slice(0, 8) : undefined)
      }),
      serverFiltered: true
    },
    params
  );

export const routeIdOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: (search) => [...routeKeys.lists, 'picker', 'id', search] as const,
      queryFn: ({ cursor, search, signal }) =>
        listRoutePage(cursor, signal, { q: search || undefined }, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/routes',
      format: (route: ActiveRoute) => ({
        value: route.id,
        label: route.slug,
        detail: route.project_name ?? route.id.slice(0, 8)
      }),
      serverFiltered: true
    },
    params
  );

export const routeRevisionOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: (search) => [...routeKeys.lists, 'picker', 'revision', search] as const,
      queryFn: ({ cursor, search, signal }) =>
        listRoutePage(cursor, signal, { q: search || undefined }, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/routes',
      format: (route: ActiveRoute) => ({
        value: route.latest_revision.id,
        label: `${route.slug} · Rev ${route.latest_revision.revision}`,
        detail: route.latest_revision.id.slice(0, 8)
      }),
      serverFiltered: true
    },
    params
  );

export const apiKeyOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: (search) => [...apiKeyKeys.root, 'picker', search] as const,
      queryFn: ({ cursor, search, signal }) =>
        listApiKeyPage(cursor, signal, { q: search || undefined }, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/api-keys',
      format: (key: ApiKey) => ({ value: key.id, label: key.name, detail: key.project_name ?? key.id.slice(0, 8) }),
      serverFiltered: true
    },
    params
  );

export const publicationOptions = (kind: PublicationKind, params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: () => [...publicationKeys.list(kind), 'picker'] as const,
      queryFn: ({ cursor, signal }) => listPublicationPage(kind, cursor, signal, PICKER_PAGE_SIZE),
      route: publicationRoutes[kind],
      format: (publication: PublicationSummary) => ({
        value: publication.id,
        label: publication.name,
        detail: publication.retired ? 'retired' : publication.id.slice(0, 8)
      })
    },
    params
  );

export const toolsetOptions = (params?: EntitySourceParams) => publicationOptions('toolsets', params);
export const agentPublicationOptions = (params?: EntitySourceParams) => publicationOptions('agents', params);

export const toolsetRevisionOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: () => [...publicationKeys.list('toolsets'), 'picker', 'revision'] as const,
      queryFn: ({ cursor, signal }) => listPublicationPage('toolsets', cursor, signal, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/toolsets',
      format: (publication: PublicationSummary) => ({
        value: publication.revision_id ?? '',
        label: publication.name,
        detail: publication.revision_id ? publication.revision_id.slice(0, 8) : 'unpublished'
      }),
      filter: (option) => option.value.length > 0
    },
    params
  );

type PricingRevisionSummary = components['schemas']['PricingRevisionSummary'];

async function listPricingRevisionPage(
  cursor?: string,
  signal?: AbortSignal,
  limit = PICKER_PAGE_SIZE
): Promise<CursorPage<PricingRevisionSummary>> {
  return unwrapPage(await apiClient.GET('/api/v1/pricing/revisions', { params: { query: { limit, cursor } }, signal }));
}

export const pricingRevisionOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: () => ['pricing', 'revisions', 'picker'] as const,
      queryFn: ({ cursor, signal }) => listPricingRevisionPage(cursor, signal, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/pricing/revisions',
      format: (revision: PricingRevisionSummary) => ({
        value: revision.id,
        label: `Revision ${revision.revision}`,
        detail: revision.source_name ?? revision.id.slice(0, 8)
      })
    },
    params
  );

async function listMCPServerPage(cursor?: string, signal?: AbortSignal, limit = PICKER_PAGE_SIZE) {
  return unwrapPage(await apiClient.GET('/api/v1/mcp-servers', { params: { query: { limit, cursor } }, signal }));
}

export const mcpServerOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: () => ['mcp-servers', 'picker'] as const,
      queryFn: ({ cursor, signal }) => listMCPServerPage(cursor, signal, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/mcp-servers',
      format: (server) => ({
        value: server.id,
        label: server.name,
        detail: server.retired_at ? 'retired' : server.id.slice(0, 8)
      })
    },
    params
  );

export function routeGroupOptions(projectId: string | (() => string)): EntitySource {
  return (params?: EntitySourceParams) => {
    const readProjectId = () => (typeof projectId === 'function' ? projectId() : projectId).trim();
    return entityOptions(
      () => {
        const id = readProjectId();
        return {
          queryKey: [...projectKeys.routeGroups(id), 'picker'] as const,
          queryFn: async ({ signal }) => {
            const doc = await getProjectRouteGroups(id, signal);
            return Object.keys(doc.groups).sort((a, b) => a.localeCompare(b));
          }
        };
      },
      'GET /api/v1/projects/{project_id}/route-groups',
      (name) => ({ value: name, label: name }),
      { ...params, enabled: () => Boolean(readProjectId()) && (params?.enabled ? params.enabled() : true) }
    );
  };
}

export const guardrailOptions: EntitySource = (params?: EntitySourceParams) =>
  entityOptions(
    () => guardrailQueries.definitions(),
    'GET /api/v1/guardrails',
    (item: GuardrailDefinition) => ({ value: item.id, label: item.name, detail: item.id }),
    params
  );

export const upstreamModelOptions: EntitySource = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: (search) => [...providerKeys.modelCatalog, 'picker', 'upstream', search] as const,
      queryFn: ({ cursor, search, signal }) =>
        listProviderModelInventoryPage(cursor, undefined, signal, search || undefined),
      route: 'GET /api/v1/provider-models',
      format: (entry: ProviderModelInventory) => ({
        value: entry.model.upstream_model,
        label: entry.model.upstream_model,
        detail: entry.provider_name || entry.model.display_name || undefined
      }),
      filter: (option) => option.value.length > 0,
      serverFiltered: true
    },
    params
  );

export const routingTargetOptions: EntitySource = (params?: EntitySourceParams) => {
  const vendors = entityOptions(
    providerQueries.vendors,
    'GET /api/v1/provider-vendors',
    (vendor: ProviderVendor): EntityOption => ({ value: `vendor:${vendor.id}`, label: vendor.name, detail: 'Vendor' }),
    params
  );
  const providers = providerOptions(params);
  return {
    get data() {
      if (vendors.data === undefined && providers.data === undefined) return undefined;
      const query = params?.search?.().trim().toLowerCase() ?? '';
      const vendorItems = (vendors.data ?? []).filter(
        (option) =>
          !query ||
          option.label.toLowerCase().includes(query) ||
          (option.detail?.toLowerCase().includes(query) ?? false) ||
          option.value.toLowerCase().includes(query)
      );
      const providerItems: EntityOption[] = (providers.data ?? []).map((option) => ({
        value: `provider:${option.value}`,
        label: option.label,
        detail: 'Provider connection'
      }));
      return [...vendorItems, ...providerItems];
    },
    get isError() {
      return vendors.isError || providers.isError;
    },
    get error() {
      return providers.error ?? vendors.error;
    },
    get isEnabled() {
      return vendors.isEnabled || providers.isEnabled;
    },
    get isAllowed() {
      return Boolean(vendors.isAllowed) || Boolean(providers.isAllowed);
    },
    get isPending() {
      return (Boolean(vendors.isAllowed) && vendors.isPending) || (Boolean(providers.isAllowed) && providers.isPending);
    },
    get isFetching() {
      return Boolean(vendors.isFetching) || Boolean(providers.isFetching);
    },
    get isFetchingNextPage() {
      return providers.isFetchingNextPage;
    },
    get hasNextPage() {
      return providers.hasNextPage;
    },
    fetchNextPage: () => providers.fetchNextPage?.() ?? Promise.resolve(undefined),
    serverFiltered: true,
    refetch: () =>
      Promise.all([
        vendors.isAllowed ? vendors.refetch() : Promise.resolve(undefined),
        providers.isAllowed ? providers.refetch() : Promise.resolve(undefined)
      ])
  };
};

export function limitTemplateOptions(projectId: string | (() => string)): EntitySource {
  return (params?: EntitySourceParams) => {
    const readProjectId = () => (typeof projectId === 'function' ? projectId() : projectId).trim();
    return entityOptions(
      () => {
        const id = readProjectId();
        return {
          queryKey: [...projectKeys.limitTemplates(id), 'picker'] as const,
          queryFn: async ({ signal }) => {
            const doc = await getProjectLimitTemplates(id, signal);
            return Object.keys(doc.templates).sort((a, b) => a.localeCompare(b));
          }
        };
      },
      'GET /api/v1/projects/{project_id}/limit-templates',
      (name) => ({ value: name, label: name }),
      { ...params, enabled: () => Boolean(readProjectId()) && (params?.enabled ? params.enabled() : true) }
    );
  };
}
