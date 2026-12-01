<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { healthKeys } from '#lib/features/health/healthKeys.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import {
    getReadiness,
    listProviderHealth,
    listRequestMetadataGatewayEpochs
  } from '#lib/features/health/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { listRuntimeGenerations } from '#lib/features/health/runtime-generations/api.js';
  import { usageCompleteness } from '#lib/features/usage/index.js';
  import { formatDate, formatTime } from '#lib/format.js';
  import GatewayEpochsPanel from '#lib/features/health/GatewayEpochsPanel.svelte';
  import ProviderHealthPanel from '#lib/features/health/ProviderHealthPanel.svelte';
  import ReadinessPanels from '#lib/features/health/ReadinessPanels.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';

  // Runtime generations and unresolved gateway epochs are installation-wide
  // reads, so they run only for principals the contract admits.
  const access = useRole();
  const persistenceAllowed = $derived(
    access.allows('GET /api/v1/usage/completeness')
  );
  const epochsAllowed = $derived(
    access.allows('GET /api/v1/request-metadata/gateway-epochs')
  );
  const generationPagination = $state(emptyCursorHistory());
  const epochPagination = $state(emptyCursorHistory());
  const refetchInterval = 15_000;
  let windowMinutes = $state(15);

  const readiness = createQuery(() => ({
    queryKey: healthKeys.readiness(),
    queryFn: ({ signal }) => getReadiness(signal),
    refetchInterval
  }));
  const providers = createQuery(() => ({
    queryKey: healthKeys.providers(windowMinutes),
    queryFn: ({ signal }) => listProviderHealth(windowMinutes, signal),
    placeholderData: keepPreviousData,
    refetchInterval
  }));
  const persistence = createQuery(() => ({
    queryKey: healthKeys.persistence(),
    queryFn: ({ signal }) => {
      const end = new Date();
      const start = new Date(end.valueOf() - 24 * 60 * 60 * 1000);
      return usageCompleteness(
        {
          start: start.toISOString(),
          end: end.toISOString()
        },
        signal
      );
    },
    enabled: persistenceAllowed,
    refetchInterval
  }));
  const generations = createQuery(() => ({
    queryKey: healthKeys.generations(generationPagination.cursor),
    queryFn: ({ signal }) =>
      listRuntimeGenerations(generationPagination.cursor, signal),
    placeholderData: keepPreviousData,
    enabled: access.globalScope,
    refetchInterval
  }));
  const epochs = createQuery(() => ({
    queryKey: healthKeys.epochs(epochPagination.cursor),
    queryFn: ({ signal }) =>
      listRequestMetadataGatewayEpochs(
        'unresolved',
        epochPagination.cursor,
        signal
      ),
    placeholderData: keepPreviousData,
    enabled: epochsAllowed,
    refetchInterval
  }));

  const panels = $derived([
    readiness,
    providers,
    ...(persistenceAllowed ? [persistence] : []),
    ...(access.globalScope ? [generations] : []),
    ...(epochsAllowed ? [epochs] : [])
  ]);
  const fetching = $derived(
    panels.map((panel) => panel.isFetching).includes(true)
  );
  const checkedAt = $derived.by(() => {
    const stamps = panels
      .map((panel) => panel.dataUpdatedAt)
      .filter((at) => at > 0);
    return stamps.length === 0 ? 0 : Math.min(...stamps);
  });

  function refresh() {
    for (const panel of panels) void panel.refetch();
  }
</script>

<PageTitle title="Health" />

<PageHeader
  title="Health"
  description="Gateway dependencies, background workers, providers, and usage accounting."
>
  {#snippet actions()}
    <button
      class="button button-secondary"
      type="button"
      onclick={refresh}
      disabled={fetching}
    >
      Refresh
    </button>
  {/snippet}
</PageHeader>
<p class="inline-status" aria-live="polite">
  Refreshes every 15 seconds.{checkedAt
    ? ` Last checked ${formatTime(checkedAt)}.`
    : ''}{fetching ? ' Checking now…' : ''}
</p>

{#if readiness.isError}
  <div class="health-problem">
    <Callout tone="danger" title="Control health is unavailable">
      {errorMessage(readiness.error, 'The control API did not respond.')} The gateway
      may still be serving its last-known-good runtime.
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => readiness.refetch()}
        >
          Retry
        </button>{/snippet}
    </Callout>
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
    <h2 id="runtime-title">Runtime generations</h2>
    <QueryView
      query={generations}
      compact
      loading="Loading runtime generations…"
      failure={errorMessage(
        generations.error,
        'Runtime generations are unavailable.'
      )}
      updating={generations.isPlaceholderData}
    >
      <ScrollTable
        label="Runtime generation history"
        busy={generations.isPlaceholderData}
      >
        <table class="data-table">
          <caption class="sr-only">
            Recently published immutable runtime generations
          </caption><thead>
            <tr>
              <th scope="col">Generation</th><th scope="col">Digest</th><th
                scope="col"
              >
                Activated by
              </th><th scope="col">Created</th><th scope="col">
                Gateway state
              </th>
            </tr>
          </thead><tbody>
            {#each generations.data?.items ?? [] as generation (generation.id)}<tr>
                <td><strong>#{generation.sequence}</strong></td><td
                  class="mono"
                >
                  {generation.sha256.slice(0, 16)}…
                </td><td>{generation.created_by_email}</td><td>
                  {formatDate(generation.created_at)}
                </td><td>
                  {#if generation.sequence === readiness.data.generation}<span
                      class="badge success"
                    >
                      Loaded
                    </span>{:else}<span class="badge">Historical</span>{/if}
                </td>
              </tr>{/each}
          </tbody>
        </table>
      </ScrollTable>
      <CursorPagination
        {...cursorPaginationProps(
          generationPagination,
          generations.isPlaceholderData ? null : generations.data?.nextCursor
        )}
        label="Runtime generation pages"
      />
    </QueryView>
  </section>
{/if}

<style>
  .health-problem {
    margin-top: 1rem;
  }
</style>
