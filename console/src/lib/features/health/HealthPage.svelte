<script lang="ts">
  import LiveRefreshControl from '#lib/components/LiveRefreshControl.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { HEALTH_POLL_INTERVAL, healthQueries } from '#lib/features/health/api.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import { formatDate } from '#lib/format.js';
  import GatewayEpochsPanel from '#lib/features/health/GatewayEpochsPanel.svelte';
  import ProviderHealthPanel from '#lib/features/health/ProviderHealthPanel.svelte';
  import ReadinessPanels from '#lib/features/health/ReadinessPanels.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';

  // Runtime generations and unresolved gateway epochs are installation-wide
  // reads, so they run only for principals the contract admits.
  const access = useRole();
  const persistenceAllowed = $derived(access.allows('GET /api/v1/usage/completeness'));
  const epochsAllowed = $derived(access.allows('GET /api/v1/request-metadata/gateway-epochs'));
  const generationPagination = $state(emptyCursorHistory());
  const epochPagination = $state(emptyCursorHistory());
  let windowMinutes = $state(15);
  let paused = $state(false);
  const pollInterval = $derived<number | false>(paused ? false : HEALTH_POLL_INTERVAL);

  const readiness = createQuery(() => healthQueries.readiness(pollInterval));
  const providers = createQuery(() => healthQueries.providers(windowMinutes, pollInterval));
  const persistence = createQuery(() => healthQueries.persistence(persistenceAllowed, pollInterval));
  const generations = createQuery(() =>
    healthQueries.generations(generationPagination.cursor, access.globalScope, pollInterval)
  );
  const epochs = createQuery(() => healthQueries.epochs(epochPagination.cursor, epochsAllowed, pollInterval));

  const panels = $derived([
    readiness,
    providers,
    ...(persistenceAllowed ? [persistence] : []),
    ...(access.globalScope ? [generations] : []),
    ...(epochsAllowed ? [epochs] : [])
  ]);
  const fetching = $derived(panels.map((panel) => panel.isFetching).includes(true));
  const checkedAt = $derived.by(() => {
    const stamps = panels.map((panel) => panel.dataUpdatedAt).filter((at) => at > 0);
    return stamps.length === 0 ? 0 : Math.min(...stamps);
  });

  function refresh() {
    return Promise.all(panels.map((panel) => panel.refetch()));
  }
</script>

<PageTitle title="Health" />

<PageHeader title="Health">
  {#snippet actions()}
    <LiveRefreshControl
      bind:paused
      intervalMs={HEALTH_POLL_INTERVAL}
      refreshing={fetching}
      lastUpdatedAt={checkedAt}
      onRefresh={refresh}
    />
  {/snippet}
</PageHeader>

{#if readiness.isError}
  <div class="health-problem">
    <QueryError
      query={readiness}
      title="Control health is unavailable"
      message={`${errorMessage(readiness.error, 'The control API did not respond.')} The gateway may still be serving its last-known-good runtime.`}
    />
  </div>
{:else if !readiness.data}
  <Skeleton label="Checking the installation…" rows={8} />
{:else}
  <ReadinessPanels
    readiness={readiness.data}
    observedAt={readiness.dataUpdatedAt}
    persistence={persistenceAllowed ? persistence : null}
  />

  {#if epochsAllowed}
    <GatewayEpochsPanel {epochs} pagination={epochPagination} {readiness} />
  {/if}

  <ProviderHealthPanel {providers} bind:windowMinutes />
{/if}

{#if readiness.data && access.globalScope}
  <section class="section" aria-labelledby="runtime-title">
    <h2 id="runtime-title">Configuration snapshots</h2>
    <QueryTable
      query={generations}
      rows={generations.data?.items}
      key={(generation) => generation.id}
      label="Configuration snapshot history"
      loading="Loading configuration snapshots…"
      columns={['Snapshot', 'Digest', 'Activated by', 'Created', 'Gateway state']}
      caption="Recently published configuration snapshots"
      emptyTitle="No configuration snapshots"
      emptyText="Published configuration snapshots will appear here after configuration changes."
      emptyWhen={false}
      failure={errorMessage(generations.error, 'Configuration snapshots are unavailable.')}
      compact
      busy={generations.isPlaceholderData}
      pages={{ state: generationPagination, next: generations.data?.nextCursor, label: 'Configuration snapshot pages' }}
    >
      {#snippet row(generation)}
        <td><strong>#{generation.sequence}</strong></td>
        <td class="mono">{generation.sha256.slice(0, 16)}…</td>
        <td>{generation.created_by_email}</td>
        <td>{formatDate(generation.created_at)}</td>
        <td>
          {#if generation.sequence === readiness.data.generation}<StatusBadge
              tone="success"
              label="Loaded"
            />{:else}<StatusBadge label="Historical" />{/if}
        </td>
      {/snippet}
    </QueryTable>
  </section>
{/if}

<style>
  .health-problem {
    margin-top: 1rem;
  }
</style>
