<script lang="ts">
  import EntityLink from '#lib/components/EntityLink.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { cursorPaginationProps, emptyCursorHistory } from '#lib/listing/pagination.js';
  import { ruleEvents } from './ruleDraft';
  import { createQuery } from '@tanstack/svelte-query';
  import { notificationQueries, type Delivery } from './api';
  import { formatDate, stateTitle } from '#lib/format.js';
  const pagination = $state(emptyCursorHistory());
  const deliveries = createQuery(() => notificationQueries.deliveries(pagination.cursor));
  const nextCursor = $derived(
    deliveries.isSuccess && !deliveries.isPlaceholderData ? deliveries.data.nextCursor : null
  );
  const statusTones: Record<Delivery['status'], StatusTone> = {
    pending: 'neutral',
    delivered: 'success',
    failed: 'danger',
    cancelled: 'neutral'
  };
  function amount(value: string | null, currency: string | null) {
    if (value == null) return '—';
    return currency ? `${value} ${currency}` : value;
  }
</script>

<QueryTable
  query={deliveries}
  rows={deliveries.data?.items}
  key={(delivery) => delivery.id}
  label="Notification deliveries"
  loading="Loading deliveries…"
  failure="Deliveries are unavailable."
  busy={deliveries.isPlaceholderData}
  emptyTitle={pagination.history.length ? 'No deliveries on this page' : 'No deliveries recorded yet'}
  emptyText={pagination.history.length
    ? 'Go back to the previous page to view earlier deliveries.'
    : 'Delivery attempts will appear here when notification rules fire.'}
  columns={[
    'Rule',
    'Event',
    'Window',
    'Threshold',
    'Accrued',
    'Limit',
    'Status',
    'Attempts',
    'Last error',
    'Last attempt'
  ]}
>
  {#snippet row(delivery)}
    <td><EntityLink kind="notification_rule" id={delivery.rule_id} label={delivery.rule_name} /></td>
    <td>
      {ruleEvents[delivery.event].label}{#if delivery.event === 'key.expiring'}<small>
          <EntityLink kind="api_key" id={delivery.api_key_id} label={delivery.api_key_name ?? delivery.api_key_id} /> · {delivery.reason
            ? stateTitle(delivery.reason)
            : ''}
          {delivery.due_at ? formatDate(delivery.due_at) : ''}
        </small>{/if}
      {#if delivery.provider_name}<small>
          <EntityLink kind="provider" id={delivery.provider_id} label={delivery.provider_name} /> · credential v{delivery.credential_version}
        </small>{/if}
    </td>
    <td><span class="mono">{delivery.window_id ?? '—'}</span></td>
    <td>{delivery.threshold_percent == null ? '—' : `${delivery.threshold_percent}%`}</td>
    <td>{amount(delivery.accrued, delivery.currency)}</td>
    <td>{amount(delivery.limit, delivery.currency)}</td>
    <td><StatusBadge label={stateTitle(delivery.status)} tone={statusTones[delivery.status]} /></td>
    <td>{delivery.attempts}</td>
    <td>{delivery.last_error_code ? stateTitle(delivery.last_error_code) : '—'}</td>
    <td>{delivery.last_attempt_at ? formatDate(delivery.last_attempt_at) : '—'}</td>
  {/snippet}
</QueryTable>

{#if pagination.history.length || nextCursor || deliveries.isPlaceholderData}
  <CursorPagination {...cursorPaginationProps(pagination, nextCursor)} label="Notification delivery pages" />
{/if}
