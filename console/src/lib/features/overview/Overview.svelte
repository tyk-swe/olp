<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { requestQueries } from '#lib/domain/requests/api.js';
  import { formatTime } from '#lib/format.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { getOverview, getTraffic } from './api.js';
  import { overviewKeys } from './api.js';
  import { setupProgress } from './setupProgress.js';
  import { isFirstRequestVerified } from './setupVerification.svelte.js';
  import OverviewActivity from './OverviewActivity.svelte';
  import OverviewQuickstartDialog from './OverviewQuickstartDialog.svelte';
  import OverviewStatusGrid from './OverviewStatusGrid.svelte';
  import OverviewTraffic from './OverviewTraffic.svelte';
  import SetupChecklist from './SetupChecklist.svelte';

  const access = useRole();
  const services = useServiceCapabilities();
  const canRead = $derived(access.allows('GET /api/v1/overview'));
  const canInspect = $derived(access.allows('GET /api/v1/requests'));
  const history = $derived(canInspect && services.limitsEnforced);
  const overview = createQuery(() => ({
    queryKey: overviewKeys.summary(),
    queryFn: ({ signal }) => getOverview(signal),
    enabled: canRead
  }));
  const recentRequests = createQuery(() => ({ ...requestQueries.overview(), enabled: history }));
  const verifiedRequest = $derived(
    (history && (recentRequests.data?.items.length ?? 0) > 0) || isFirstRequestVerified()
  );
  const progress = $derived(overview.data && setupProgress(overview.data, access.user, { verifiedRequest }));
  const canDismissChecklist = $derived(
    Boolean(overview.data && overview.data.active_routes > 0 && overview.data.usable_api_key)
  );
  let checklistCollapsed = $state(false);
  let quickstartOpen = $state(false);
  let panelsEl = $state<HTMLDivElement>();

  function collapseChecklist() {
    const origin = panelsEl?.querySelector('[data-checklist-toggle="collapse"]');
    checklistCollapsed = true;
    void restoreFocusAfterUnmount(
      () => panelsEl?.querySelector<HTMLButtonElement>('[data-checklist-toggle="expand"]'),
      { origin, preventScroll: true }
    );
  }

  function expandChecklist() {
    const origin = panelsEl?.querySelector('[data-checklist-toggle="expand"]');
    checklistCollapsed = false;
    void restoreFocusAfterUnmount(
      () => panelsEl?.querySelector<HTMLButtonElement>('[data-checklist-toggle="collapse"]'),
      { origin, preventScroll: true }
    );
  }
  const onboarding = $derived(
    Boolean(canRead && progress && !progress.complete && !(canDismissChecklist && checklistCollapsed))
  );
  const showRequests = $derived(canInspect);
  const showTraffic = $derived(
    !onboarding &&
      services.limitsEnforced &&
      access.allows('GET /api/v1/usage/summary') &&
      access.allows('GET /api/v1/usage/time-series')
  );
  const traffic = createQuery(() => ({
    queryKey: overviewKeys.traffic(),
    queryFn: ({ signal }) => getTraffic(signal),
    enabled: showTraffic && (!canRead || !overview.isPending)
  }));
  const endpoint = $derived(`${page.url.origin}/v1`);
  const panels = $derived([
    ...(canRead ? [overview] : []),
    ...(showTraffic ? [traffic] : []),
    ...(history ? [recentRequests] : [])
  ]);
  const refreshing = $derived(panels.some((panel) => panel.isFetching));
  const updated = $derived(panels.length ? Math.min(...panels.map((panel) => panel.dataUpdatedAt)) : 0);

  function refresh() {
    for (const panel of panels) void panel.refetch();
    if (canInspect && !services.limitsEnforced) void services.retry();
  }
</script>

<PageHeader title="Overview">
  {#snippet actions()}
    {#if updated}
      <span class="updated">Updated {formatTime(updated)}</span>
    {/if}
    {#if panels.length}
      <Button small onclick={refresh} busy={refreshing}>
        <NavIcon name="refresh" size={15} /> Refresh
      </Button>
    {/if}
  {/snippet}
</PageHeader>

<div class="card summary">
  <div class="panels" class:split={canRead && (onboarding || showTraffic)} bind:this={panelsEl}>
    {#if onboarding && progress}
      <SetupChecklist
        {progress}
        canCollapse={canDismissChecklist}
        onCollapse={collapseChecklist}
        onOpenQuickstart={() => (quickstartOpen = true)}
      />
    {:else if showTraffic}
      <section class="traffic" aria-label="Request traffic">
        <QueryView
          query={traffic}
          loading="Loading request traffic…"
          failure="Request traffic is unavailable."
          keepOnRefreshError
          compact
        >
          {#if traffic.data}
            <OverviewTraffic data={traffic.data} />
          {/if}
        </QueryView>
      </section>
    {/if}
    {#if canRead}
      <section class="gateway" aria-label="Gateway configuration">
        <QueryView
          query={overview}
          loading="Checking gateway configuration…"
          failure="Gateway configuration is unavailable."
          keepOnRefreshError
          compact
        >
          {#if overview.data}
            <OverviewStatusGrid data={overview.data} />
            {#if !onboarding && progress && !progress.complete}
              <SetupChecklist {progress} compact onExpand={expandChecklist} />
            {/if}
          {/if}
        </QueryView>
      </section>
    {/if}
  </div>
  <section class="endpoint" aria-labelledby="endpoint-title">
    <h2 id="endpoint-title">Client endpoint</h2>
    <div class="address">
      <code>{endpoint}</code>
      <CopyButton value={endpoint} context="OpenAI-compatible base URL" class="button button-sm button-quiet" />
    </div>
    <div class="endpoint-actions">
      <Button variant="secondary" small onclick={() => (quickstartOpen = true)}>
        <NavIcon name="code" size={15} /> Quickstart
      </Button>
      {#if access.allows('POST /api/v1/playground')}
        <a class="button button-secondary button-sm" href={resolve('playground')}>
          <NavIcon name="playground" size={15} /> Playground
        </a>
      {/if}
    </div>
  </section>
</div>

{#if quickstartOpen}
  <OverviewQuickstartDialog onClose={() => (quickstartOpen = false)} />
{/if}

{#if showRequests}
  <OverviewActivity {services} {recentRequests} />
{/if}

<style>
  .updated {
    margin-right: 0.375rem;
    color: var(--foreground-subtle);
    font-size: var(--text-control-sm);
    font-variant-numeric: tabular-nums;
  }
  .panels {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
  }
  .panels :global(.overview-heading) {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.25rem 0.75rem;
  }
  .panels.split {
    grid-template-columns: minmax(0, 2fr) minmax(17.5rem, 1fr);
  }
  .traffic,
  .gateway {
    min-width: 0;
    padding: var(--pad-card);
  }
  .gateway {
    display: flex;
    flex-direction: column;
  }
  .split .gateway {
    border-left: 1px solid var(--border);
  }
  .endpoint {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 1rem;
    padding: 0.75rem var(--pad-card);
    border-top: 1px solid var(--border);
    border-radius: 0 0 var(--radius-card) var(--radius-card);
    background: var(--surface-subtle);
  }
  .endpoint h2 {
    font-size: var(--text-control-sm);
    font-weight: 500;
  }
  .address {
    display: flex;
    min-width: 0;
    flex: 1;
    align-items: center;
    gap: 0.5rem;
  }
  .endpoint-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
  code {
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }
  @media (max-width: 48rem) {
    .traffic,
    .gateway {
      padding-block: 0.875rem;
    }
    .panels.split {
      grid-template-columns: minmax(0, 1fr);
    }
    .split .gateway {
      border-top: 1px solid var(--border);
      border-left: none;
    }
    .endpoint {
      justify-content: space-between;
      gap: 0 0.5rem;
      padding-block: 0.375rem;
    }
    .address {
      flex-basis: 100%;
      order: 1;
      justify-content: space-between;
    }
  }
  @media (max-width: 30rem) {
    .updated {
      display: none;
    }
  }
</style>
