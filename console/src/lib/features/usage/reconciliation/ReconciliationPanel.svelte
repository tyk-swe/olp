<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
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

  const byProvider = $derived.by(() => {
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
    return groups;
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

    <QueryView
      query={report}
      loading="Loading reconciliation…"
      failure="The reconciliation report is unavailable."
      emptyWhen={!(report.data?.items ?? []).length}
      compact
    >
      {#snippet empty()}
        <EmptyState title="No billing data">Configure a billing import on a provider connection.</EmptyState>
      {/snippet}
      <ScrollTable label="Billing reconciliation">
        <table class="data-table">
          <caption class="sr-only">Billing reconciliation</caption>
          <thead>
            <tr>
              <th scope="col">Day</th><th scope="col">Attributed</th><th scope="col"> Invoiced </th><th scope="col">
                Capture
              </th><th scope="col"> Unpriced share </th><th scope="col">Notes</th>
            </tr>
          </thead>
          {#each [...byProvider] as [providerId, group] (providerId)}
            <tbody>
              <tr class="recon-provider">
                <th scope="rowgroup" colspan="6">{providerName(providerId)}</th>
              </tr>
              {#each group.items as item (item.day)}
                <tr>
                  <td>{item.day}</td><td>
                    {formatCost(item.attributed_cost, report.data?.currency)}
                  </td><td>{invoice(item, report.data?.currency)}</td><td>
                    {item.capture_rate != null
                      ? percent(item.capture_rate)
                      : reasonText(item.capture_rate_unavailable_reason)}
                  </td><td>{percent(item.unpriced_share)}</td><td>
                    {#if item.provisional}<span class="badge warning">
                        Provisional
                      </span>{/if}{#if item.import?.last_error_code}<small>
                        Import error: {stateTitle(item.import.last_error_code)}
                      </small>{/if}
                  </td>
                </tr>
              {/each}
              {#if group.totals}
                <tr class="recon-totals">
                  <td><strong>Totals</strong> (covered days)</td><td>
                    {formatCost(group.totals.attributed_cost_covered, report.data?.currency)}
                  </td><td>
                    {group.totals.capture_rate_unavailable_reason === 'currency_mismatch'
                      ? 'Currency differs'
                      : group.totals.invoiced_cost == null
                        ? '—'
                        : formatCost(group.totals.invoiced_cost, report.data?.currency)}
                  </td><td>{percent(group.totals.capture_rate)}</td><td>
                    {percent(group.totals.unpriced_share)}
                  </td><td></td>
                </tr>
              {/if}
            </tbody>
          {/each}
        </table>
      </ScrollTable>
    </QueryView>
  </section>
{/if}

<style>
  .recon-provider th {
    background: var(--surface-subtle);
  }
  .recon-totals td {
    font-weight: 500;
  }
  small {
    display: block;
    color: var(--foreground-muted);
  }
</style>
