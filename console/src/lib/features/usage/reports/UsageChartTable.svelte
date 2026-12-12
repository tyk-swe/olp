<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import type { UsagePoint } from '#lib/features/usage/usage.js';
  import { formatBudget } from '#lib/format.js';

  let { points, bucketLabel }: { points: UsagePoint[]; bucketLabel: (value: string | null | undefined) => string } =
    $props();
</script>

<Advanced label="View chart data">
  <ScrollTable label="Chart data table">
    <table class="data-table">
      <caption class="sr-only"> Exact usage values shown in the time-series chart </caption>
      <thead>
        <tr>
          <th scope="col">Bucket</th>
          <th scope="col" class="num">Requests</th>
          <th scope="col" class="num">Input tokens</th>
          <th scope="col" class="num">Cached input</th>
          <th scope="col" class="num">Cache write</th>
          <th scope="col" class="num">Output tokens</th>
          <th scope="col" class="num">Estimated cost</th>
          <th scope="col">Status</th>
        </tr>
      </thead>
      <tbody>
        {#each points as point (point.bucket)}
          <tr>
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
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</Advanced>
