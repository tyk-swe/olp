<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { createQuery } from '@tanstack/svelte-query';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { requestQueries } from '#lib/domain/requests/queries.js';
  import { getOverview } from '#lib/features/overview/api.js';
  import OverviewActivity from '#lib/features/overview/OverviewActivity.svelte';
  import { overviewKeys } from '#lib/features/overview/overviewKeys.js';
  import OverviewStatusGrid from '#lib/features/overview/OverviewStatusGrid.svelte';
  import SetupChecklist from '#lib/features/overview/SetupChecklist.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { setupProgress } from './setupProgress';

  const access = useRole();
  const services = useServiceCapabilities();
  const overview = createQuery(() => ({
    queryKey: overviewKeys.summary(),
    queryFn: ({ signal }) => getOverview(signal)
  }));
  const recentRequests = createQuery(() => ({
    ...requestQueries.overview(),
    enabled: services.retentionEnforced
  }));
  const activeProviders = $derived(overview.data?.active_providers ?? 0);
  const readyRoutes = $derived(overview.data?.active_routes ?? 0);
  const endpoint = $derived(`${page.url.origin}/v1`);

  const progress = $derived(
    setupProgress({
      loading: overview.isPending,
      failed: overview.isError,
      activeProvider: activeProviders > 0,
      enabledModels: (overview.data?.enabled_models ?? 0) > 0,
      activeRoute: readyRoutes > 0,
      apiKey: Boolean(overview.data?.usable_api_key),
      grant: access.user
    })
  );
  const onboarding = $derived(
    progress.settled &&
      !progress.complete &&
      access.allows('POST /api/v1/providers')
  );

  function refreshSetup() {
    void overview.refetch();
  }
</script>

<PageHeader
  title={onboarding
    ? 'Bring your first model route online.'
    : 'Gateway overview'}
  description={onboarding
    ? 'Connect a provider, review its models, and publish a route for your clients.'
    : 'Review your gateway configuration and recent requests.'}
>
  {#snippet actions()}
    {#if progress.complete}
      <a class="button button-primary" href={resolve('requests')}>
        Explore requests
      </a>
    {:else if progress.nextStep}
      <a class="button button-primary" href={resolve(progress.nextStep.href)}>
        {progress.nextStep.label}
      </a>
    {/if}
  {/snippet}
</PageHeader>

<OverviewStatusGrid {overview} {activeProviders} {readyRoutes} />

<SetupChecklist {progress} onRetry={refreshSetup} />

<section class="card section endpoint" aria-labelledby="endpoint-title">
  <div class="endpoint-intro">
    <h2 id="endpoint-title">Client endpoint</h2>
    <p class="section-help">
      After activation, use your route slug as the model in SDK requests to this
      URL.
    </p>
  </div>
  <div class="endpoint-row">
    <code>{endpoint}</code>
    <CopyButton value={endpoint} ariaLabel="Copy OpenAI-compatible base URL" />
    {#if access.allows('POST /api/v1/playground')}
      <a class="button button-quiet button-sm" href={resolve('playground')}>
        Open the playground
      </a>
    {/if}
  </div>
</section>

<OverviewActivity {services} {recentRequests} />

<style>
  .endpoint {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space) 1.5rem;
    padding: var(--pad-card);
  }

  .endpoint-intro {
    min-width: 0;
    flex: 1 1 18rem;
  }

  .endpoint-row {
    display: flex;
    min-width: 0;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }

  code {
    min-width: 0;
    padding: 0.375rem 0.75rem;
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }
</style>
