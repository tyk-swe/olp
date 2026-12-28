<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { publicationKeys } from '#lib/domain/publications/api.js';
  import { formatCost, formatInteger } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { getPromptMetrics, setPromptLabelSplit, type Publication, type PublicationLabel } from './publicationApi.js';

  let {
    publication,
    canManage,
    onUpdated
  }: { publication: Publication; canManage: boolean; onUpdated: (updated: Publication) => void } = $props();

  let labelFilter = $state<'' | PublicationLabel>('');
  let windowDays = $state('7');
  let promotingKey = $state('');
  let promoteError = $state('');

  const labelOptions = [
    { value: '' as '' | PublicationLabel, label: 'All labels' },
    { value: 'production' as '' | PublicationLabel, label: 'Production' },
    { value: 'staging' as '' | PublicationLabel, label: 'Staging' }
  ];
  const windowOptions = [
    { value: '1', label: 'Last 24h' },
    { value: '7', label: 'Last 7d' },
    { value: '30', label: 'Last 30d' }
  ];

  const metricsQuery = createQuery(() => ({
    queryKey: publicationKeys.metrics(publication.id, labelFilter, windowDays),
    queryFn: ({ signal }) => {
      const days = Number.parseInt(windowDays, 10) || 7;
      const end = new Date();
      const start = new Date(end.getTime() - days * 24 * 60 * 60 * 1000);
      return getPromptMetrics(
        publication.id,
        { start: start.toISOString(), end: end.toISOString(), ...(labelFilter ? { label: labelFilter } : {}) },
        signal
      );
    },
    notifyOnChangeProps: 'all'
  }));

  function activeWeightFor(revisionId: string, label: string): number | null {
    const targets = publication.labels?.[label];
    if (!targets) return null;
    const match = targets.find((t) => t.revision_id === revisionId);
    return match ? match.weight : null;
  }

  async function promote(revisionId: string, label: PublicationLabel) {
    if (!canManage || promotingKey) return;
    promotingKey = `${revisionId}:${label}`;
    promoteError = '';
    try {
      const updated = await setPromptLabelSplit(
        { id: publication.id, etag: publication.etag },
        label,
        [{ revision_id: revisionId, weight: 100 }],
        false,
        crypto.randomUUID()
      );
      onUpdated(updated);
      notify(`Promoted ${revisionId.slice(0, 8)} to 100% on ${label}.`);
    } catch (cause) {
      promoteError = errorMessage(cause, 'Failed to promote revision.');
    } finally {
      promotingKey = '';
    }
  }

  const formatMs = (v: number | null) => (v === null ? '—' : `${Math.round(v)} ms`);
  const formatPct = (v: number) => `${(v * 100).toFixed(1)}%`;
  const columns = $derived([
    'Revision',
    'Label',
    'Weight',
    'Requests',
    'Error rate',
    'Mean / P95',
    'Tokens (in/out)',
    'Est. cost',
    ...(canManage ? ['Action'] : [])
  ]);
</script>

<div class="stack metrics-panel" data-testid="prompt-revision-metrics">
  <div class="metrics-head">
    <h3>Per-revision live metrics</h3>
    <div class="metrics-controls">
      <SelectField inline label="Filter metrics by label" options={labelOptions} bind:value={labelFilter} />
      <SelectField inline label="Metrics time window" options={windowOptions} bind:value={windowDays} />
      <Button
        variant="quiet"
        busy={metricsQuery.isFetching}
        disabled={metricsQuery.isFetching}
        onclick={() => void metricsQuery.refetch()}
      >
        Refresh
      </Button>
    </div>
  </div>

  {#if promoteError}
    <Callout tone="danger" title="Promotion failed">
      {promoteError}
      {#snippet actions()}
        <Button small variant="quiet" onclick={() => (promoteError = '')}>Dismiss</Button>
      {/snippet}
    </Callout>
  {/if}

  <QueryTable
    query={metricsQuery}
    label="Per-revision live metrics"
    loading="Loading revision metrics…"
    errorTitle="Failed to load prompt revision metrics"
    keepOnRefreshError
    rows={metricsQuery.data?.items}
    key={(row) => `${row.revision_id}:${row.label}`}
    {columns}
    compact
    emptyTitle="No live traffic recorded"
    emptyText="No live traffic recorded for this prompt in the selected window."
  >
    {#snippet row(item)}
      {@const weight = activeWeightFor(item.revision_id, item.label)}
      {@const promoteKey = `${item.revision_id}:${item.label}`}
      <td class="mono">{item.revision_id ? item.revision_id.slice(0, 8) : '—'}</td>
      <td>
        {#if item.label}
          <StatusBadge tone={item.label === 'production' ? 'success' : ''} label={item.label} />
        {:else}
          <span class="section-help">pinned</span>
        {/if}
      </td>
      <td>{weight !== null ? `${weight}%` : '—'}</td>
      <td>{formatInteger(item.requests)}</td>
      <td>
        <StatusBadge
          tone={item.error_rate > 0.05 ? 'danger' : item.error_rate > 0 ? 'warning' : 'success'}
          label={`${formatPct(item.error_rate)} (${item.errors})`}
        />
      </td>
      <td class="mono">{formatMs(item.mean_latency_ms)} / {formatMs(item.p95_latency_ms)}</td>
      <td class="mono">{formatInteger(item.input_tokens)} / {formatInteger(item.output_tokens)}</td>
      <td class="mono">{formatCost(item.estimated_cost, 'USD')}</td>
      {#if canManage}
        <td>
          {#if item.revision_id && (item.label === 'production' || item.label === 'staging') && weight !== 100}
            <Button
              variant="quiet"
              srContext={`revision ${item.revision_id.slice(0, 8)} on ${item.label}`}
              busy={promotingKey === promoteKey}
              disabled={Boolean(promotingKey)}
              onclick={() => void promote(item.revision_id, item.label as PublicationLabel)}
            >
              Promote 100%
            </Button>
          {:else if weight === 100}
            <span class="section-help">100% active</span>
          {/if}
        </td>
      {/if}
    {/snippet}
  </QueryTable>
</div>

<style>
  .metrics-panel {
    border-top: 1px solid var(--border);
    padding-top: 1rem;
  }
  .metrics-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    flex-wrap: wrap;
  }
  .metrics-controls {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
</style>
