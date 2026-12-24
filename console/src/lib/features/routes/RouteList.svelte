<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import Menu from '#lib/components/Menu.svelte';

  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutation } from '#lib/editing/action.svelte.js';

  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { retiringTargets } from '#lib/features/routes/drafts/routeTargetModel.js';

  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { listRouteDraftPage, retireRoute } from '#lib/features/routes/api.js';
  import { listRoutePage, routeKeys, routeQueries, type ActiveRoute } from '#lib/domain/routes/api.js';
  import { projectOptions } from '#lib/domain/projects/api.js';
  import { getOverview, overviewKeys } from '#lib/features/overview/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { RouteListState } from '#lib/features/routes/routeListState.js';
  import { routePublishHandoff } from '#lib/features/routes/routePublishHandoff.svelte.js';

  const GLOBAL_PROJECT = '__global__';

  let { listState = $bindable() }: { listState: RouteListState } = $props();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/routes'));
  const canImportLiteLLM = $derived(access.allows('POST /api/v1/configuration/import/litellm'));
  const canCreateKey = $derived(access.allows('POST /api/v1/api-keys'));
  const canTestPlayground = $derived(access.allows('POST /api/v1/playground'));
  const queryClient = useQueryClient();
  const retireMutation = useMutation();
  const retiring = $derived(retireMutation.key || null);
  const published = $derived(routePublishHandoff.current);
  const overview = createQuery(() => ({
    queryKey: overviewKeys.summary(),
    queryFn: ({ signal }) => getOverview(signal),
    enabled: Boolean(published) && access.allows('GET /api/v1/overview')
  }));
  const nextHandoff = $derived.by(() => {
    if (!published) return null;
    if (!overview.data?.usable_api_key && canCreateKey) {
      return {
        label: 'Create an API key',
        href: resolve('keys/new'),
        description: `Route ${published.slug} (revision ${published.revision}) is live. Create an API key to authenticate requests.`
      };
    }
    if (canTestPlayground) {
      return {
        label: 'Test in Playground',
        href: `${resolve('playground')}?route=${encodeURIComponent(published.slug)}`,
        description: `Route ${published.slug} (revision ${published.revision}) is live and ready to verify in Playground.`
      };
    }
    return { label: '', href: '', description: `Route ${published.slug} (revision ${published.revision}) is live.` };
  });
  const filtering = $derived(
    Boolean(listState.search.trim()) || listState.status !== 'all' || listState.project !== 'all'
  );

  const drafts = createQuery(() => {
    const cursor = listState.draft.cursor;
    return {
      queryKey: routeKeys.draftPage(cursor),
      queryFn: ({ signal }) => listRouteDraftPage(cursor, signal),
      placeholderData: keepPreviousData
    };
  });
  const activeRoutes = createQuery(() => {
    const cursor = listState.route.cursor;
    return {
      queryKey: routeKeys.page(cursor),
      queryFn: ({ signal }) => listRoutePage(cursor, signal),
      placeholderData: keepPreviousData
    };
  });
  const allRoutes = createQuery(() => ({ ...routeQueries.all(), enabled: filtering }));
  const memberships = projectOptions();

  const projectFilterOptions = $derived.by(() => {
    const byKey: Record<string, string> = {};
    for (const project of memberships.data ?? []) {
      byKey[project.value] = project.label;
    }
    for (const item of allRoutes.data ?? activeRoutes.data?.items ?? []) {
      const key = item.project_id ?? item.project_name;
      if (key && !(key in byKey)) {
        byKey[key] = item.project_name ?? key;
      }
    }
    return Object.entries(byKey)
      .sort((a, b) => a[1].localeCompare(b[1]))
      .map(([value, label]) => ({ value, label }));
  });

  const filteredRoutes = $derived.by(() => {
    const items = allRoutes.data ?? [];
    const query = listState.search.trim().toLowerCase();
    return items.filter((item) => {
      if (query && !item.slug.toLowerCase().includes(query)) return false;
      if (listState.status !== 'all' && item.state !== listState.status) return false;
      if (listState.project === GLOBAL_PROJECT) {
        if (item.project_id || item.project_name) return false;
      } else if (listState.project !== 'all') {
        if (item.project_id !== listState.project && item.project_name !== listState.project) return false;
      }
      return true;
    });
  });

  const tableQuery = $derived(filtering ? allRoutes : activeRoutes);
  const tableRows = $derived(filtering ? filteredRoutes : activeRoutes.data?.items);
  const tableBusy = $derived(filtering ? allRoutes.isFetching : activeRoutes.isPlaceholderData);

  const rawFilterResultStatus = $derived.by(() => {
    if (!filtering || allRoutes.isPending || allRoutes.isError || allRoutes.isFetching || allRoutes.isPlaceholderData) {
      return '';
    }
    const count = filteredRoutes.length;
    if (count === 0) return 'No matching routes';
    return count === 1 ? '1 matching route' : `${count} matching routes`;
  });

  let filterResultStatus = $state('');
  let lastSearch = '';

  $effect(() => {
    const next = rawFilterResultStatus;
    const search = listState.search;
    if (!next) {
      filterResultStatus = '';
      lastSearch = search;
      return;
    }
    if (search === lastSearch) {
      filterResultStatus = next;
      return;
    }
    const timer = setTimeout(() => {
      lastSearch = search;
      filterResultStatus = next;
    }, 200);
    return () => clearTimeout(timer);
  });

  async function retire(item: ActiveRoute) {
    if (retiring !== null) return;
    if (
      !(await confirmAction({
        title: `Retire ${item.slug}?`,
        body: 'Clients calling this route get errors until you restore and activate a revision.',
        confirmLabel: 'Retire route',
        danger: true
      }))
    )
      return;
    await retireMutation.submit(
      [item.id, item.etag] as const,
      (input, requestId) => retireRoute(...input, requestId),
      async () => {
        await queryClient.invalidateQueries({ queryKey: routeKeys.lists });
      },
      { key: item.id, failure: (error) => `${item.slug}: ${errorMessage(error)}` }
    );
  }
</script>

<PageTitle title="Routes" />
<PageHeader title="Routes">
  {#snippet actions()}
    {#if canManage}<a class="button button-primary" href={resolve('routes/new')}>New route</a>{/if}
  {/snippet}
</PageHeader>
{#if nextHandoff}
  <div class="publish-handoff">
    <Callout tone="success" title="Route published">
      {nextHandoff.description}
      {#snippet actions()}
        {#if nextHandoff.href}
          <a
            class="button button-primary button-sm"
            href={nextHandoff.href}
            onclick={() => routePublishHandoff.clear()}
          >
            {nextHandoff.label}
          </a>
        {/if}
        <Button variant="quiet" small onclick={() => routePublishHandoff.clear()}>Dismiss</Button>
      {/snippet}
    </Callout>
  </div>
{/if}
{#if retireMutation.error}<div class="retire-error"><FormErrorSummary message={retireMutation.error} /></div>{/if}
<div class="filter-bar route-filters" role="search">
  <label class="form-field route-search">
    <span class="sr-only">Search routes</span>
    <input type="search" bind:value={listState.search} placeholder="Search routes…" />
  </label>
  <label class="form-field">
    <span class="sr-only">Status</span>
    <SelectField inline label="Status" bind:value={listState.status}>
      <option value="all">All statuses</option>
      <option value="active">Active</option>
      <option value="retired">Retired</option>
    </SelectField>
  </label>
  <label class="form-field">
    <span class="sr-only">Project</span>
    <SelectField inline label="Project" bind:value={listState.project}>
      <option value="all">All projects</option>
      <option value={GLOBAL_PROJECT}>Installation-wide</option>
      {#each projectFilterOptions as project (project.value)}
        <option value={project.value}>{project.label}</option>
      {/each}
    </SelectField>
  </label>
</div>
<QueryTable
  query={tableQuery}
  rows={tableRows}
  key={(item) => item.id}
  label="Routes"
  loading="Loading published routes…"
  columns={[
    { label: 'Public slug', class: 'route-slug-col' },
    'Status',
    'Latest revision',
    'Operations',
    'Targets',
    'Activated',
    { label: 'Actions', hidden: true }
  ]}
  emptyTitle={filtering ? 'No matching routes' : 'No published routes'}
  emptyText={filtering
    ? 'Adjust the filters to find a route.'
    : 'Create and publish a route to expose an OpenAI-compatible model endpoint.'}
  busy={tableBusy}
  compact
  resultStatus={filterResultStatus}
  emptyWhen={filtering ? !allRoutes.isPending && !filteredRoutes.length : !activeRoutes.data?.items.length}
  pages={filtering
    ? undefined
    : { state: listState.route, next: activeRoutes.data?.nextCursor, label: 'Published route pages' }}
>
  {#snippet emptyAction()}
    {#if canManage}
      <a class="button button-primary" href={resolve('routes/new')}>New route</a>
    {/if}
    {#if !filtering && canImportLiteLLM}
      <a class="button button-secondary" href={`${resolve('settings/configuration')}?format=litellm`}>
        Import LiteLLM config
      </a>
    {/if}
  {/snippet}
  {#snippet row(item)}
    {@const retiringCount = retiringTargets(item.latest_revision.targets)}
    {@const isActive = item.state === 'active'}
    <td class="route-slug-col">
      <strong><code>{item.slug}</code></strong><br />
      <small>{item.project_name ?? 'Installation-wide'}</small>
    </td>
    <td><StatusBadge tone={isActive ? 'success' : 'neutral'} label={stateTitle(item.state)} /></td>
    <td>
      Revision {item.latest_revision.revision}<br />
      <small>{item.revision_count} total</small>
    </td>
    <td>{item.latest_revision.operations.map(stateTitle).join(', ')}</td>
    <td>
      {item.latest_revision.targets.length}{#if retiringCount}<br /><StatusBadge
          tone="warning"
          label={`${retiringCount} retiring`}
        />{/if}
    </td>
    <td>
      {formatDate(item.latest_revision.activated_at)}<br />
      <small>{item.created_by_email ?? 'A removed account'}</small>
    </td>
    <td>
      <div class="row-actions">
        {#if isActive && canManage}
          <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}`)}>Edit</a>
          <Menu label={`Actions for ${item.slug}`}>
            {#if canTestPlayground}
              <a href={`${resolve('playground')}?route=${encodeURIComponent(item.slug)}`}>Test in Playground</a>
            {/if}
            <a href={resolve(`routes/new?clone=${encodeURIComponent(item.id)}`)}>Clone</a>
            <a href={resolve(`routes/${item.id}/revisions`)}>History</a>
            <hr />
            <button
              type="button"
              class="danger"
              disabled={retiring !== null || (!filtering && activeRoutes.isPlaceholderData)}
              onclick={() => retire(item)}
            >
              {retiring === item.id ? 'Retiring…' : 'Retire'}
            </button>
          </Menu>
        {:else if isActive && canTestPlayground}
          <a
            class="button button-secondary button-sm"
            href={`${resolve('playground')}?route=${encodeURIComponent(item.slug)}`}
          >
            Test in Playground
          </a>
          <Menu label={`Actions for ${item.slug}`}>
            <a href={resolve(`routes/${item.id}/revisions`)}>History</a>
          </Menu>
        {:else}
          <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}/revisions`)}>History</a>
        {/if}
      </div>
    </td>
  {/snippet}
</QueryTable>
<QueryError query={drafts} title="Could not load drafts" />
{#if drafts.data?.items.length}
  <section class="section route-section" aria-labelledby="draft-routes-heading">
    <h2 id="draft-routes-heading">Unpublished drafts</h2>
    <QueryTable
      query={drafts}
      rows={drafts.data?.items}
      key={(item) => item.id}
      label="Unpublished drafts table"
      loading="Loading route drafts…"
      columns={['Model slug', 'Updated', { label: 'Actions', hidden: true }]}
      emptyTitle="No unpublished drafts"
      emptyText="Draft routes waiting for activation will appear here."
      busy={drafts.isPlaceholderData}
      compact
      pages={{ state: listState.draft, next: drafts.data?.nextCursor, label: 'Route draft pages' }}
    >
      {#snippet row(item)}
        <td><code>{item.slug}</code><br /><small>{item.project_name ?? 'Installation-wide'}</small></td>
        <td>{formatDate(item.updated_at)}</td>
        <td>
          <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}?draft=1`)}>
            {canManage ? 'Edit draft' : 'View draft'}
          </a>
        </td>
      {/snippet}
    </QueryTable>
  </section>
{:else if drafts.isSuccess && listState.draft.history.length}
  <Button small onclick={cursorPaginationProps(listState.draft, null).onPrevious}>Previous drafts</Button>
{/if}

<style>
  .route-section :global(.scroll-table) {
    margin-top: 0;
  }

  .publish-handoff,
  .retire-error {
    margin-bottom: 0.75rem;
  }

  .route-filters {
    margin-top: 0;
    margin-bottom: 1rem;
    gap: 0.5rem;
  }

  .route-search {
    flex: 1 1 15rem;
    max-width: 24rem;
  }

  .route-slug-col,
  :global(.data-table th.route-slug-col) {
    min-width: 15rem;
  }

  .route-slug-col code {
    overflow-wrap: break-word;
    word-break: normal;
  }

  .row-actions {
    display: flex;
    flex-wrap: nowrap;
    align-items: center;
    justify-content: flex-end;
    gap: 0.375rem;
  }

  @media (max-width: 40rem) {
    .route-slug-col,
    :global(.data-table th.route-slug-col) {
      min-width: 0;
    }
  }
</style>
