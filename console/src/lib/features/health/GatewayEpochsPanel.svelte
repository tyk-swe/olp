<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import {
    acknowledgeRequestMetadataGatewayEpoch,
    type Readiness,
    type RequestMetadataGatewayEpoch
  } from '#lib/features/health/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import { type CursorPage } from '#lib/management/http.js';
  import { formatDate } from '#lib/format.js';

  let {
    epochs,
    pagination,
    readiness
  }: {
    epochs: CreateQueryResult<CursorPage<RequestMetadataGatewayEpoch>>;
    pagination: CursorHistory;
    readiness: CreateQueryResult<Readiness>;
  } = $props();

  const epochAction = useAction();
  const busyEpoch = $derived(epochAction.key);
  const empty = $derived(epochs.data?.items.length === 0 && pagination.history.length === 0);

  async function acknowledgeEpoch(processEpoch: string, gateway: string) {
    if (
      !(await confirmAction({
        title: `Acknowledge the unclean shutdown on ${gateway}?`,
        body: 'Use this once you’ve looked into it. The gap evidence stays on record.',
        confirmLabel: 'Acknowledge'
      }))
    )
      return;
    await epochAction.run(
      () => acknowledgeRequestMetadataGatewayEpoch(processEpoch),
      async () => {
        notify(`Epoch ${processEpoch} acknowledged. Historical completeness evidence remains retained.`);
        await Promise.all([epochs.refetch(), readiness.refetch()]);
      },
      { key: processEpoch, failure: (error) => errorMessage(error, 'The epoch could not be acknowledged.') }
    );
  }
</script>

<section class="section" aria-labelledby="epochs-title">
  <div class="section-heading">
    <div>
      <h2 id="epochs-title">Unresolved gateway epochs</h2>
      <p class="section-help">
        An unclean shutdown keeps readiness degraded until an operator investigates and acknowledges it. Acknowledgement
        is audited and never deletes the retained loss or uncertainty evidence.
      </p>
    </div>
  </div>
  {#if epochAction.error}<div class="epoch-problem"><FormErrorSummary message={epochAction.error} /></div>{/if}
  <QueryTable
    query={epochs}
    rows={epochs.data?.items}
    key={(epoch) => epoch.process_epoch}
    label="Unresolved request metadata gateway epochs"
    loading="Loading gateway epochs…"
    columns={[
      'Gateway',
      'Lifecycle',
      'Writer',
      'Accepted / persisted',
      'Dropped / abandoned',
      'Uncertain lower bound',
      'Acknowledged',
      { label: 'Action', hidden: true }
    ]}
    caption="Unclean request metadata gateway process epochs awaiting operator acknowledgement"
    emptyTitle="No unclean gateway epochs"
    emptyText="Nothing is waiting for acknowledgement."
    emptyWhen={empty}
    failure={errorMessage(epochs.error, 'Gateway epochs are unavailable.')}
    compact
    busy={epochs.isPlaceholderData}
    pages={empty
      ? undefined
      : { state: pagination, next: epochs.data?.nextCursor, label: 'Unresolved gateway epoch pages' }}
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
        <span class="badge {epoch.retrying ? 'warning' : ''}">
          {epoch.retrying ? 'Retrying' : 'Not retrying'}
        </span><small>
          {epoch.writer_closed ? 'Writer closed' : 'Writer open'}
        </small>
      </td>
      <td>{epoch.accepted} / {epoch.persisted}</td>
      <td>{epoch.dropped} / {epoch.abandoned}</td>
      <td>{epoch.uncertain_event_lower_bound}</td>
      <td>
        {epoch.acknowledged_at
          ? formatDate(epoch.acknowledged_at)
          : 'Not acknowledged'}{#if epoch.acknowledged_by}<small class="mono">
            {epoch.acknowledged_by}
          </small>{/if}
      </td>
      <td>
        <Button
          small
          onclick={() => acknowledgeEpoch(epoch.process_epoch, epoch.gateway_instance)}
          busy={busyEpoch === epoch.process_epoch}
          disabled={(Boolean(busyEpoch) && busyEpoch !== epoch.process_epoch) || epochs.isPlaceholderData}
        >
          {busyEpoch === epoch.process_epoch ? 'Acknowledging…' : 'Acknowledge epoch'}
        </Button>
      </td>
    {/snippet}
  </QueryTable>
</section>

<style>
  .epoch-problem {
    margin-bottom: 0.75rem;
  }
  .section-help {
    max-width: 48rem;
  }
  td small,
  td code {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    overflow-wrap: anywhere;
  }
</style>
