<script lang="ts">
  import { resolve } from '$app/paths';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { formatCompact, formatInteger } from '#lib/format.js';
  import { stepBucketIndex } from '#lib/features/usage/reports/usageChart.js';
  import { usageSearch } from '#lib/features/usage/reports/usageState.js';
  import type { Traffic } from './api.js';

  const hour = 60 * 60 * 1000;
  const clock = new Intl.DateTimeFormat('en-US', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });

  function hourlyTraffic({ period, points }: Traffic) {
    const start = Date.parse(period.filters.start);
    const end = Date.parse(period.filters.end);
    const first = Math.floor(start / hour) * hour;
    const counts = new Map(points.map((point) => [Date.parse(point.bucket), point.request_count]));
    const slots = Array.from({ length: Math.ceil((end - first) / hour) }, (_, index) => {
      const time = first + index * hour;
      const from = clock.format(Math.max(time, start));
      const to = clock.format(Math.min(time + hour, end));
      const count = counts.get(time);
      const requests =
        count === undefined ? 'No records' : `${formatInteger(count)} ${count === 1 ? 'request' : 'requests'}`;
      return { time, from, to, count, label: `${from} – ${to} · ${requests}` };
    });
    const peak = Math.max(1, ...counts.values());
    const unit = 10 ** Math.floor(Math.log10(peak));
    const ceiling = Math.ceil(peak / unit) * unit;
    return { slots, ceiling };
  }

  const { data }: { data: Traffic } = $props();
  const chart = $derived(hourlyTraffic(data));
  let scrubber = $state<HTMLInputElement>();
  let index = $state<number | null>(null);
  const active = $derived(index === null || !data.points.length ? undefined : chart.slots[index]);
  const readout = $derived(active ? active.label : '');

  function inspect(event: KeyboardEvent) {
    const step = stepBucketIndex(index, chart.slots.length, event.key);
    if (!step.handled) return;
    if (event.key !== 'Escape') event.preventDefault();
    index = step.next;
  }

  function point(event: PointerEvent & { currentTarget: HTMLDivElement }) {
    const bounds = event.currentTarget.getBoundingClientRect();
    if (!bounds.width) return;
    const slot = Math.floor(((event.clientX - bounds.left) / bounds.width) * chart.slots.length);
    index = Math.max(0, Math.min(slot, chart.slots.length - 1));
  }
</script>

<div class="overview-heading">
  <h2>Requests <span>Last 24 hours</span></h2>
  <a class="action-link" href={resolve(`usage?${usageSearch(data.period)}`)}>
    Usage <NavIcon name="arrow" size={14} />
  </a>
</div>
<div class="total">
  <strong>{formatInteger(data.count)}</strong>
  <span aria-live="polite">{readout}</span>
</div>
{#if data.points.length}
  <div class="chart">
    <div class="scale" aria-hidden="true">
      <span>{formatCompact(chart.ceiling)}</span>
      {#if chart.ceiling % 2 === 0}<span>{formatCompact(chart.ceiling / 2)}</span>{/if}
      <span>0</span>
    </div>
    <div class="plot">
      <div
        class="bars"
        aria-hidden="true"
        onpointerdown={(event) => {
          event.preventDefault();
          scrubber?.focus({ preventScroll: true });
          point(event);
        }}
        onpointermove={point}
        onpointerleave={() => {
          if (!scrubber?.matches(':focus')) index = null;
        }}
      >
        {#each chart.slots as slot (slot.time)}
          <div class="slot" class:active={slot === active}>
            {#if slot.count}
              <div class="bar" style:height={`${(slot.count / chart.ceiling) * 100}%`}></div>
            {/if}
          </div>
        {/each}
      </div>
      <input
        bind:this={scrubber}
        type="range"
        min="0"
        max={chart.slots.length - 1}
        value={index ?? 0}
        aria-label="Inspect hourly requests"
        aria-valuetext={readout || 'No hour selected'}
        oninput={(event) => (index = event.currentTarget.valueAsNumber)}
        onkeydown={inspect}
        onblur={() => (index = null)}
      />
    </div>
    <div class="times" aria-hidden="true">
      <span>{chart.slots[0].from}</span>
      <span>{chart.slots[6].from}</span>
      <span>{chart.slots[12].from}</span>
      <span>{chart.slots[18].from}</span>
      <span>{chart.slots.at(-1)?.to}</span>
    </div>
  </div>
{:else}
  <p class="no-traffic muted">No hourly activity recorded in this period</p>
{/if}
{#if data.completeness.kind === 'warning'}
  <p class="coverage" class:danger={data.completeness.danger} role={data.completeness.danger ? 'alert' : 'status'}>
    <NavIcon name="warning" size={15} />
    {data.completeness.title}
  </p>
{/if}

<style>
  h2 span {
    margin-left: 0.375rem;
    color: var(--foreground-subtle);
    font-size: var(--text-control-sm);
    font-weight: 400;
    letter-spacing: normal;
  }
  .total {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.25rem;
    margin: 0.375rem 0 1.125rem;
    font-variant-numeric: tabular-nums;
  }
  .total strong {
    font-size: 2.25rem;
    font-weight: 550;
    line-height: 1.2;
    letter-spacing: -0.045em;
    overflow-wrap: anywhere;
  }
  .total span {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .chart {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    grid-template-rows: 7rem auto;
    gap: 0.625rem 0.75rem;
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
    line-height: 1;
  }
  .scale,
  .times {
    display: flex;
    justify-content: space-between;
  }
  .scale {
    flex-direction: column;
    align-items: end;
    margin-block: -0.5em;
  }
  .times {
    grid-column: 2;
  }
  .plot {
    position: relative;
    border-block: 1px solid var(--border);
  }
  .plot::before {
    content: '';
    position: absolute;
    inset: 50% 0 auto;
    border-top: 1px dashed var(--border);
  }
  .plot:has(:focus-visible) {
    outline: 2px solid var(--focus);
    outline-offset: 3px;
  }
  .bars,
  input {
    position: absolute;
    inset: 0;
    width: 100%;
    height: 100%;
  }
  input {
    pointer-events: none;
    opacity: 0;
  }
  .bars {
    display: flex;
    cursor: crosshair;
  }
  .slot {
    display: flex;
    flex: 1;
    align-items: end;
    justify-content: center;
  }
  .bar {
    width: 74%;
    min-height: 1px;
    border-radius: 2px 2px 0 0;
    background: var(--chart);
  }
  .slot.active {
    background: var(--surface-hover);
  }
  .bars:has(.active) .slot:not(.active) .bar {
    opacity: 0.5;
  }
  .no-traffic {
    display: grid;
    min-height: 8rem;
    place-items: center;
    border-block: 1px dashed var(--border);
    font-size: var(--text-control-sm);
  }
  .coverage {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    margin-top: 0.75rem;
    color: var(--warning);
    font-size: var(--text-control-sm);
  }
  .coverage :global(svg) {
    flex: none;
  }
  .coverage.danger {
    color: var(--danger);
  }
  @media (max-width: 30rem) {
    .chart {
      grid-template-rows: 5.5rem auto;
      gap: 0.5rem;
    }
    .times span:nth-child(even) {
      display: none;
    }
    .total {
      margin: 0.25rem 0 0.875rem;
    }
    .total strong {
      font-size: 1.875rem;
    }
  }
  @media (forced-colors: active) {
    .bar {
      forced-color-adjust: none;
    }
    .active {
      outline: 1px solid Highlight;
    }
  }
</style>
