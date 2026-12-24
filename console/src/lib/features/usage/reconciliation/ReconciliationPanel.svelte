<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { SvelteMap } from 'svelte/reactivity';
  import { formatCost, stateTitle } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { components } from '#lib/management/schema.js';
  import { apiClient } from '#lib/session/client.js';
  import { unwrap } from '#lib/management/http.js';
  import { usageKeys } from '#lib/features/usage/usage.js';
  import { providerQueries } from '#lib/domain/providers/api.js';

  type ReconciliationReport = components['schemas']['ReconciliationReport'];
  type ReconciliationItem = ReconciliationReport['items'][number];
  type ReconciliationTotals = ReconciliationReport['totals'][number];
  type ReconciliationRow =
    | { kind: 'provider'; id: string; name: string }
    | { kind: 'item'; id: string; item: ReconciliationItem }
    | { kind: 'totals'; id: string; totals: ReconciliationTotals };

  /** Invoiced-vs-attributed report over [start, end) UTC days; ≤ 93 days. */
  async function getReconciliation(start: string, end: string, signal?: AbortSignal): Promise<ReconciliationReport> {
    const response = await apiClient.GET('/api/v1/usage/reconciliation', { params: { query: { start, end } }, signal });
    return unwrap(response);
  }

  let { start, end }: { start: string; end: string } = $props();

  const access = useRole();
  const canRead = $derived(access.allows('GET /api/v1/usage/reconciliation'));

  const DAY_MS = 24 * 60 * 60 * 1000;
  const MAX_DAYS = 93;

  function dayOf(instant: string): string {
    return new Date(instant).toISOString().slice(0, 10);
  }

  const range = $derived.by(() => {
    let first = dayOf(start);
    let last = dayOf(end);
    if (last <= first) last = new Date(Date.parse(first) + DAY_MS).toISOString().slice(0, 10);
    let clamped = false;
    const span = (Date.parse(last) - Date.parse(first)) / DAY_MS;
    if (span > MAX_DAYS) {
      first = new Date(Date.parse(last) - MAX_DAYS * DAY_MS).toISOString().slice(0, 10);
      clamped = true;
    }
    return { first, last, clamped };
  });

  const report = createQuery(() => ({
    queryKey: usageKeys.reconciliation(range.first, range.last),
    queryFn: ({ signal }) => getReconciliation(range.first, range.last, signal),
    enabled: canRead
  }));

  const providers = createQuery(() => ({ ...providerQueries.all(), enabled: canRead }));

  const providerName = $derived.by(() => {
    const names = new SvelteMap<string, string>();
    for (const provider of providers.data ?? []) names.set(provider.id, provider.name);
    return (id: string) => names.get(id) ?? id;
  });

  const rows = $derived.by((): ReconciliationRow[] => {
    if (!(report.data?.items ?? []).length) return [];
    const groups = new SvelteMap<string, { items: ReconciliationItem[]; totals: ReconciliationTotals | undefined }>();
    for (const item of report.data?.items ?? []) {
      const group = groups.get(item.provider_id) ?? { items: [], totals: undefined };
      group.items.push(item);
      groups.set(item.provider_id, group);
    }
    for (const totals of report.data?.totals ?? []) {
      const group = groups.get(totals.provider_id) ?? { items: [], totals: undefined };
      group.totals = totals;
      groups.set(totals.provider_id, group);
    }
    const flat: ReconciliationRow[] = [];
    for (const [providerId, group] of groups) {
      flat.push({ kind: 'provider', id: `provider:${providerId}`, name: providerName(providerId) });
      for (const item of group.items) {
        flat.push({ kind: 'item', id: `item:${providerId}:${item.day}`, item });
      }
      if (group.totals) {
        flat.push({ kind: 'totals', id: `totals:${providerId}`, totals: group.totals });
      }
    }
    return flat;
  });

  function percent(ratio: string | null | undefined): string {
    if (ratio == null || ratio === '') return '—';
    const value = Number(ratio);
    if (!Number.isFinite(value)) return '—';
    return `${(value * 100).toFixed(1)}%`;
  }

  function invoice(item: ReconciliationItem, currency?: string): string {
    if (item.invoiced_currency?.includes(','))
      return `Multiple currencies (${item.invoiced_currency.split(',').join(', ')})`;
    if (item.invoiced_cost == null) return '—';
    return formatCost(item.invoiced_cost, item.invoiced_currency ?? currency);
  }

  function reasonText(reason: string | null | undefined): string {
    switch (reason) {
      case 'not_imported':
        return 'Not imported';
      case 'zero_invoice':
        return 'No invoice';
      case 'currency_mismatch':
        return 'Currency differs';
      default:
        return reason ?? '';
    }
  }
</script>

{#if canRead}
  <section class="section" aria-labelledby="reconciliation-heading">
    <h2 class="sr-only" id="reconciliation-heading">Billing reconciliation</h2>
    <p class="section-help">
      UTC days {range.first} to {range.last} (end excluded).
      {#if range.clamped}
        The report covers at most {MAX_DAYS} days, so only the most recent
        {MAX_DAYS} are shown.
      {/if}
    </p>

    <QueryTable
      query={report}
      {rows}
      key={(entry) => entry.id}
      label="Billing reconciliation"
      loading="Loading reconciliation…"
      failure="The reconciliation report is unavailable."
      emptyTitle="No billing data"
      emptyText="Configure a billing import on a provider connection."
      compact
      columns={['Day', 'Attributed', 'Invoiced', 'Capture', 'Unpriced share', 'Notes']}
      rowClass={(entry) =>
        entry.kind === 'provider' ? 'recon-provider' : entry.kind === 'totals' ? 'recon-totals' : undefined}
    >
      {#snippet row(entry)}
        {#if entry.kind === 'provider'}
          <th scope="rowgroup" colspan="6">{entry.name}</th>
        {:else if entry.kind === 'item'}
          {@const item = entry.item}
          <td>{item.day}</td>
          <td>{formatCost(item.attributed_cost, report.data?.currency)}</td>
          <td>{invoice(item, report.data?.currency)}</td>
          <td>
            {item.capture_rate != null ? percent(item.capture_rate) : reasonText(item.capture_rate_unavailable_reason)}
          </td>
          <td>{percent(item.unpriced_share)}</td>
          <td>
            {#if item.provisional}<StatusBadge
                tone="warning"
                label="Provisional"
              />{/if}{#if item.import?.last_error_code}
              <small>
                Import error: {stateTitle(item.import.last_error_code)}
              </small>
            {/if}
          </td>
        {:else}
          <td><strong>Totals</strong> (covered days)</td>
          <td>{formatCost(entry.totals.attributed_cost_covered, report.data?.currency)}</td>
          <td>
            {entry.totals.capture_rate_unavailable_reason === 'currency_mismatch'
              ? 'Currency differs'
              : entry.totals.invoiced_cost == null
                ? '—'
                : formatCost(entry.totals.invoiced_cost, report.data?.currency)}
          </td>
          <td>{percent(entry.totals.capture_rate)}</td>
          <td>{percent(entry.totals.unpriced_share)}</td>
          <td></td>
        {/if}
      {/snippet}
    </QueryTable>
  </section>
{/if}

<style>
  :global(.recon-provider th) {
    background: var(--surface-subtle);
  }
  :global(.recon-totals td) {
    font-weight: 500;
  }
  small {
    display: block;
    color: var(--foreground-muted);
  }
</style>
