<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SavedFilters from '#lib/features/usage/SavedFilters.svelte';
  import { usageKeys } from '#lib/features/usage/usage.js';

  import type { Snippet } from 'svelte';
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import {
    usageActivity,
    usageFeedback,
    usageFeedbackBreakdown,
    usageTelemetry,
    usageTelemetryBreakdown
  } from '#lib/domain/usage/api.js';
  import {
    cacheStatistics,
    cacheStatisticsFilters,
    usageBreakdown,
    exportUsageCsv
  } from '#lib/features/usage/usage.js';
  import { getApiKey } from '#lib/domain/api-keys/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import UsageDetails from './UsageDetails.svelte';
  import UsageReport from './UsageReport.svelte';
  import UsageFilterForm from './UsageFilterForm.svelte';
  import { completenessFromSummary } from './completenessPresentation.js';
  import UsageCompletenessStatus from './UsageCompletenessStatus.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import { useExportController } from '#lib/editing/exportController.svelte.js';

  import {
    applyUsageDraft,
    clearedUsageState,
    defaultUsageState,
    draftToSearchParams,
    readUsageState,
    usageDraft,
    usageProblem,
    usageSearch,
    type UsageChartMetric,
    type UsageState
  } from './usageState.js';

  const { children }: { children?: Snippet } = $props();

  // The default window is taken whenever the URL changes, so returning to a
  // bare /usage later shows the last 24 hours from then, not from mount.
  const applied = $derived(readUsageState(page.url.searchParams, defaultUsageState()));
  const urlProblem = $derived(usageProblem(applied));
  const hasNarrowingFilters = $derived(
    Object.entries(applied.filters).some(
      ([key, value]) => key !== 'start' && key !== 'end' && (Array.isArray(value) ? value.length > 0 : Boolean(value))
    )
  );
  let draft = $state(usageDraft(defaultUsageState()));
  let validation = $state<string | null>(null);

  const exports = useExportController({ csv: { label: 'CSV', fallback: 'The export could not be created.' } });

  $effect(() => {
    draft = usageDraft(applied);
    validation = null;
    exports.reset();
  });
  $effect(() => {
    if (!urlProblem && page.url.search !== `?${usageSearch(applied)}`) {
      void showUsage(applied, true);
    }
  });

  const role = useRole();
  const canViewCacheStats = $derived(role.allows('GET /api/v1/cache/statistics'));
  const canViewTelemetry = $derived(role.allows('GET /api/v1/usage/telemetry'));
  const canViewFeedback = $derived(role.allows('GET /api/v1/usage/feedback'));

  const queryClient = useQueryClient();
  const usage = createQuery(() => {
    const snapshot = { filters: applied.filters, dimension: applied.dimension, granularity: applied.granularity };
    return {
      queryKey: usageKeys.report(JSON.stringify(snapshot)),
      enabled: !urlProblem,
      queryFn: async ({ signal }) => {
        const [{ summary, points }, breakdown, apiKey] = await Promise.all([
          usageActivity(snapshot.filters, snapshot.granularity, signal),
          usageBreakdown(snapshot.filters, snapshot.dimension, signal),
          // The key only adds its budget; a key that can't be read, such
          // as a removed one, leaves the report itself intact.
          snapshot.filters.api_key_id
            ? getApiKey(snapshot.filters.api_key_id, signal).catch(() => null)
            : Promise.resolve(null)
        ]);
        return { summary, points, breakdown: breakdown.items, completeness: completenessFromSummary(summary), apiKey };
      }
    };
  });

  const telemetry = createQuery(() => {
    const snapshot = { filters: applied.filters, granularity: applied.granularity };
    return {
      queryKey: usageKeys.telemetry(JSON.stringify(snapshot)),
      enabled: !urlProblem && canViewTelemetry,
      notifyOnChangeProps: 'all',
      queryFn: ({ signal }) => usageTelemetry(snapshot.filters, snapshot.granularity, signal)
    };
  });

  const telemetryBreakdown = createQuery(() => {
    const snapshot = { filters: applied.filters, dimension: applied.dimension };
    return {
      queryKey: usageKeys.telemetryBreakdown(JSON.stringify(snapshot)),
      enabled: !urlProblem && canViewTelemetry,
      notifyOnChangeProps: 'all',
      queryFn: ({ signal }) => usageTelemetryBreakdown(snapshot.filters, snapshot.dimension, signal)
    };
  });

  const feedback = createQuery(() => {
    const snapshot = { filters: applied.filters, granularity: applied.granularity };
    return {
      queryKey: usageKeys.feedback(JSON.stringify(snapshot)),
      enabled: !urlProblem && canViewFeedback,
      notifyOnChangeProps: 'all',
      queryFn: ({ signal }) => usageFeedback(snapshot.filters, snapshot.granularity, signal)
    };
  });

  const feedbackBreakdown = createQuery(() => {
    const snapshot = { filters: applied.filters, dimension: applied.dimension };
    return {
      queryKey: usageKeys.feedbackBreakdown(JSON.stringify(snapshot)),
      enabled: !urlProblem && canViewFeedback,
      notifyOnChangeProps: 'all',
      queryFn: ({ signal }) => usageFeedbackBreakdown(snapshot.filters, snapshot.dimension, signal)
    };
  });

  const cacheStats = createQuery(() => {
    const filters = cacheStatisticsFilters(applied.filters);
    return {
      queryKey: usageKeys.cacheStatistics(filters),
      enabled: !urlProblem && canViewCacheStats,
      notifyOnChangeProps: 'all',
      queryFn: ({ signal }) => cacheStatistics(filters, signal)
    };
  });

  const refreshing = $derived(
    usage.isFetching ||
      (canViewTelemetry && (telemetry.isFetching || telemetryBreakdown.isFetching)) ||
      (canViewFeedback && (feedback.isFetching || feedbackBreakdown.isFetching)) ||
      (canViewCacheStats && cacheStats.isFetching)
  );

  function refreshUsage() {
    void usage.refetch();
    if (canViewTelemetry) {
      void telemetry.refetch();
      void telemetryBreakdown.refetch();
    }
    if (canViewFeedback) {
      void feedback.refetch();
      void feedbackBreakdown.refetch();
    }
    if (canViewCacheStats) void cacheStats.refetch();
    void queryClient.invalidateQueries({ queryKey: usageKeys.unpriced(applied.filters) });
  }

  function showUsage(state: UsageState, replace = false) {
    return goto(resolve(`usage?${usageSearch(state)}`), { replace, reset: false });
  }

  function changeMetric(metric: UsageChartMetric) {
    if ((applied.metric ?? 'requests') === metric) return;
    void showUsage({ ...applied, metric });
  }

  function apply(range?: Pick<UsageState['filters'], 'start' | 'end'>) {
    const state = range ? readUsageState(draftToSearchParams(draft, range), applied) : applyUsageDraft(draft, applied);
    validation = usageProblem(state);
    if (!validation) {
      exports.reset();
      void showUsage(state);
    }
  }

  function clear() {
    exports.reset();
    void showUsage(clearedUsageState(draft, new Date(), applied.metric ?? 'requests'));
  }

  function exportCsv() {
    void exports.run('csv', {
      fetch: (signal) => exportUsageCsv(applied.filters, applied.dimension, signal),
      filename: 'olp-usage.csv',
      type: 'text/csv'
    });
  }
</script>

<div class="toolbar">
  <SavedFilters
    scope="usage"
    search={`?${usageSearch(applied)}`}
    apply={(search) => {
      void showUsage(readUsageState(new URLSearchParams(search), defaultUsageState()));
    }}
  />
  <div class="page-actions">
    {@render children?.()}
    <Button onclick={refreshUsage} busy={refreshing} disabled={Boolean(urlProblem)}>Refresh</Button>
    <Button onclick={exportCsv} busy={exports.busy('csv')} disabled={Boolean(urlProblem)}>
      {exports.busy('csv') ? 'Exporting…' : 'Download CSV'}
    </Button>
  </div>
</div>
{#if exports.hasErrors}<div class="problem-row stack">
    {#each exports.errors as problem (problem.slot)}
      <Callout tone="danger" title={`${problem.label} export failed`}>{problem.message}</Callout>
    {/each}
  </div>{/if}
<UsageFilterForm bind:draft {hasNarrowingFilters} onApply={apply} onReset={clear} />

{#if validation}<div class="problem-row">
    <Callout tone="danger">{validation}</Callout>
  </div>{/if}

{#if urlProblem}
  <div class="problem-row"><Callout tone="danger">{urlProblem}</Callout></div>
{:else}
  <div class="usage-body">
    <QueryView
      query={usage}
      loading="Calculating usage…"
      failure={errorMessage(usage.error, 'Usage could not be loaded.')}
      retryLabel="Try again"
    >
      {#if usage.data}
        <UsageCompletenessStatus completeness={usage.data.completeness} />
        <UsageDetails apiKey={usage.data.apiKey} completeness={usage.data.completeness} summary={usage.data.summary} />

        <UsageReport
          report={{ summary: usage.data.summary, points: usage.data.points, breakdown: usage.data.breakdown }}
          {applied}
          cacheStats={canViewCacheStats ? cacheStats : undefined}
          telemetry={canViewTelemetry ? telemetry : undefined}
          telemetryBreakdown={canViewTelemetry ? telemetryBreakdown : undefined}
          feedback={canViewFeedback ? feedback : undefined}
          feedbackBreakdown={canViewFeedback ? feedbackBreakdown : undefined}
          onMetricChange={changeMetric}
        />
      {/if}
    </QueryView>
  </div>
{/if}

<style>
  .problem-row,
  .usage-body {
    margin-top: 1rem;
  }
</style>
