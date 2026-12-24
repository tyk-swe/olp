<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import { acknowledgeGatewayEpoch, type Readiness, type GatewayEpoch } from '#lib/features/health/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import { type CursorPage } from '#lib/management/http.js';
  import { SECTION_COPY } from '#lib/copy/glossary.js';
  import { formatDate } from '#lib/format.js';

  let {
    epochs,
    pagination,
    readiness
  }: {
    epochs: CreateQueryResult<CursorPage<GatewayEpoch>>;
    pagination: CursorHistory;
    readiness: CreateQueryResult<Readiness>;
  } = $props();

  const epochAction = useAction();
  const busyEpoch = $derived(epochAction.key);
  const empty = $derived(epochs.data?.items.length === 0 && pagination.history.length === 0);

  async function acknowledgeEpoch(processEpoch: string) {
    await epochAction.run(
      () => acknowledgeGatewayEpoch(processEpoch),
      async () => {
        notify(`Restart ${processEpoch} marked reviewed. Historical completeness evidence remains retained.`);
        await Promise.all([epochs.refetch(), readiness.refetch()]);
      },
      { key: processEpoch, failure: (error) => errorMessage(error, SECTION_COPY.gatewayRestarts.acknowledgeFailure) }
    );
  }
</script>

<section class="section" aria-labelledby="epochs-title">
  <div class="section-heading">
    <h2 id="epochs-title">{SECTION_COPY.gatewayRestarts.heading}</h2>
  </div>
  {#if epochAction.error}<div class="epoch-problem"><FormErrorSummary message={epochAction.error} /></div>{/if}
  <QueryTable
    query={epochs}
    rows={epochs.data?.items}
    key={(epoch) => epoch.process_epoch}
    label={SECTION_COPY.gatewayRestarts.tableLabel}
    loading={SECTION_COPY.gatewayRestarts.loading}
    columns={[
      'Gateway',
      'Lifecycle',
      SECTION_COPY.gatewayRestarts.writerColumn,
      'Accepted / persisted',
      'Dropped / abandoned',
      'Uncertain lower bound',
      'Reviewed',
      { label: 'Action', hidden: true }
    ]}
    caption={SECTION_COPY.gatewayRestarts.caption}
    emptyTitle={SECTION_COPY.gatewayRestarts.emptyTitle}
    emptyText={SECTION_COPY.gatewayRestarts.emptyText}
    emptyWhen={empty}
    failure={errorMessage(epochs.error, SECTION_COPY.gatewayRestarts.failure)}
    compact
    busy={epochs.isPlaceholderData}
    pages={empty
      ? undefined
      : { state: pagination, next: epochs.data?.nextCursor, label: SECTION_COPY.gatewayRestarts.pagesLabel }}
  >
    {#snippet row(epoch)}
      <td>
        <strong>{epoch.gateway_instance}</strong><code>
          {epoch.process_epoch}
        </code>
      </td>
      <td>
        Started {formatDate(epoch.started_at)}<small>
          Detected {formatDate(epoch.stale_detected_at ?? epoch.updated_at)}
        </small><small>
          {epoch.gracefully_closed_at ? `Closed ${formatDate(epoch.gracefully_closed_at)}` : 'Never closed gracefully'}
        </small>
      </td>
      <td>
        <StatusBadge
          label={epoch.retrying ? 'Retrying' : 'Not retrying'}
          tone={epoch.retrying ? 'warning' : 'neutral'}
        /><small>
          {epoch.writer_closed ? SECTION_COPY.gatewayRestarts.writerClosed : SECTION_COPY.gatewayRestarts.writerOpen}
        </small>
      </td>
      <td>{epoch.accepted} / {epoch.persisted}</td>
      <td>{epoch.dropped} / {epoch.abandoned}</td>
      <td>{epoch.uncertain_event_lower_bound}</td>
      <td>
        {epoch.acknowledged_at ? formatDate(epoch.acknowledged_at) : 'Not reviewed'}{#if epoch.acknowledged_by}<small
            class="mono"
          >
            {epoch.acknowledged_by}
          </small>{/if}
      </td>
      <td>
        <Button
          small
          onclick={() => acknowledgeEpoch(epoch.process_epoch)}
          busy={busyEpoch === epoch.process_epoch}
          disabled={(Boolean(busyEpoch) && busyEpoch !== epoch.process_epoch) || epochs.isPlaceholderData}
        >
          {busyEpoch === epoch.process_epoch
            ? SECTION_COPY.gatewayRestarts.acknowledgingButton
            : SECTION_COPY.gatewayRestarts.acknowledgeButton}
        </Button>
      </td>
    {/snippet}
  </QueryTable>
</section>

<style>
  .epoch-problem {
    margin-bottom: 0.75rem;
  }
  td small,
  td code {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    overflow-wrap: anywhere;
  }
</style>
