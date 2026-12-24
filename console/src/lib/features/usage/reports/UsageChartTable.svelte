<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import type { UsagePoint } from '#lib/domain/usage/api.js';
  import { formatBudget } from '#lib/format.js';

  let { points, bucketLabel }: { points: UsagePoint[]; bucketLabel: (value: string | null | undefined) => string } =
    $props();
</script>

<Advanced label="View chart data">
  <QueryTable
    emptyText="Choose an interval with recorded activity."
    rows={points}
    key={(point) => point.bucket}
    label="Chart data table"
    caption="Exact usage values shown in the time-series chart"
    columns={[
      'Bucket',
      { label: 'Requests', num: true },
      { label: 'Input tokens', num: true },
      { label: 'Cached input', num: true },
      { label: 'Cache write', num: true },
      { label: 'Output tokens', num: true },
      { label: 'Estimated cost', num: true },
      'Status'
    ]}
  >
    {#snippet row(point)}
      <td>{bucketLabel(point.bucket)}</td>
      <td class="num">{point.request_count}</td>
      <td class="num">{point.input_tokens}</td>
      <td class="num">{point.cached_input_tokens ?? '—'}</td>
      <td class="num">{point.cache_write_input_tokens ?? '—'}</td>
      <td class="num">{point.output_tokens}</td>
      <td class="num">
        {point.estimated_cost ? formatBudget(point.estimated_cost, point.currency) : 'Unpriced'}
      </td>
      <td>
        {point.incomplete_count > 0
          ? `${point.incomplete_count} incomplete`
          : point.unpriced_count > 0
            ? `${point.unpriced_count} unpriced`
            : 'Complete'}
      </td>
    {/snippet}
  </QueryTable>
</Advanced>
