<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import InfoPopover from '#lib/components/InfoPopover.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { SvelteSet } from 'svelte/reactivity';
  import { formatDurationMs, type WaterfallNode, type WaterfallStatus } from './waterfallTree.js';

  let {
    nodes,
    totalDurationMs,
    selectedId = null,
    onSelect,
    truncationNotice = null,
    emptyTitle = 'No timeline entries',
    emptyText = 'Correlated requests and OpenTelemetry spans will appear here once recorded.'
  }: {
    nodes: WaterfallNode[];
    totalDurationMs: number;
    selectedId?: string | null;
    onSelect?: (node: WaterfallNode) => void;
    truncationNotice?: string | null;
    emptyTitle?: string;
    emptyText?: string;
  } = $props();

  const collapsed = new SvelteSet<string>();

  function toggleCollapse(nodeKey: string, event: MouseEvent) {
    event.stopPropagation();
    if (collapsed.has(nodeKey)) {
      collapsed.delete(nodeKey);
    } else {
      collapsed.add(nodeKey);
    }
  }

  const visibleNodes = $derived.by(() => {
    const result: WaterfallNode[] = [];
    const hiddenDepthStack: number[] = [];
    for (const node of nodes) {
      while (hiddenDepthStack.length > 0 && node.depth <= hiddenDepthStack[hiddenDepthStack.length - 1]) {
        hiddenDepthStack.pop();
      }
      if (hiddenDepthStack.length > 0) continue;
      result.push(node);
      if (node.hasChildren && collapsed.has(node.nodeKey)) {
        hiddenDepthStack.push(node.depth);
      }
    }
    return result;
  });

  function badgeTone(status: WaterfallStatus): StatusTone {
    switch (status) {
      case 'error':
        return 'danger';
      case 'warning':
        return 'warning';
      case 'ok':
        return 'success';
      default:
        return 'neutral';
    }
  }

  const rulerTicks = $derived([
    { pct: 0, label: '0 ms' },
    { pct: 25, label: formatDurationMs(totalDurationMs * 0.25) },
    { pct: 50, label: formatDurationMs(totalDurationMs * 0.5) },
    { pct: 75, label: formatDurationMs(totalDurationMs * 0.75) },
    { pct: 100, label: formatDurationMs(totalDurationMs) }
  ]);
</script>

{#if truncationNotice}
  <div class="truncation-banner">
    <Callout tone="warning">{truncationNotice}</Callout>
  </div>
{/if}

{#if nodes.length === 0}
  <EmptyState title={emptyTitle}>{emptyText}</EmptyState>
{:else}
  <div class="card waterfall" role="region" aria-label="Trace waterfall timeline">
    <div class="waterfall-header" aria-hidden="true">
      <div class="col-label">Operation / span</div>
      <div class="col-status">Status</div>
      <div class="col-timeline">
        <div class="ruler">
          {#each rulerTicks as tick (tick.pct)}
            <span class="tick" style={`left: ${tick.pct}%`}>{tick.label}</span>
          {/each}
        </div>
      </div>
      <div class="col-duration">Duration</div>
    </div>

    <ul class="waterfall-rows" aria-label="Timeline rows">
      {#each visibleNodes as node (node.id)}
        {@const isSelected = selectedId === node.id}
        {@const isCollapsed = collapsed.has(node.nodeKey)}
        <li
          class="waterfall-row"
          class:selected={isSelected}
          class:error-row={node.status === 'error'}
          data-node-id={node.id}
          data-depth={node.depth}
        >
          <div class="col-label" style={`padding-left: ${node.depth * 1.1}rem`}>
            {#if node.hasChildren}
              <button
                type="button"
                class="toggle-btn"
                aria-expanded={!isCollapsed}
                aria-label={`${isCollapsed ? 'Expand' : 'Collapse'} ${node.label}`}
                onclick={(event) => toggleCollapse(node.nodeKey, event)}
              >
                {isCollapsed ? '▸' : '▾'}
              </button>
            {:else}
              <span class="leaf-spacer" aria-hidden="true"></span>
            {/if}
            <button type="button" class="row-select" aria-pressed={isSelected} onclick={() => onSelect?.(node)}>
              <span class="kind-tag" class:request-tag={node.kind === 'request'}>
                {node.kind === 'request' ? 'REQ' : 'SPAN'}
              </span>
              <span class="node-titles">
                <strong class="node-label">{node.label}</strong>
                {#if node.sublabel}
                  <small class="node-sublabel mono">{node.sublabel}</small>
                {/if}
              </span>
            </button>
            {#if node.isOrphan}
              <InfoPopover
                label={`Orphan span details for ${node.label}`}
                text="Parent span not found in this trace"
                tone="warning"
                class="orphan-trigger"
              >
                {#snippet trigger()}
                  <span class="orphan-tag">orphan</span>
                {/snippet}
              </InfoPopover>
            {/if}
          </div>

          <div class="col-status">
            <StatusBadge tone={badgeTone(node.status)} label={node.statusText} />
          </div>

          <div class="col-timeline">
            <div class="bar-track" aria-hidden="true">
              <div
                class="bar-fill"
                class:bar-error={node.status === 'error'}
                class:bar-warning={node.status === 'warning'}
                class:bar-request={node.kind === 'request' && node.status !== 'error' && node.status !== 'warning'}
                style={`left: ${node.offsetPct}%; width: ${node.widthPct}%`}
              ></div>
            </div>
            <span class="sr-only">
              {`Starts at +${formatDurationMs(node.offsetMs)}, duration ${formatDurationMs(node.durationMs)}`}
            </span>
          </div>

          <div class="col-duration mono">
            <InfoPopover
              label={`Timing for ${node.label}`}
              text={`${node.label}: +${formatDurationMs(node.offsetMs)}, duration ${formatDurationMs(node.durationMs)}`}
              class="duration-trigger"
            >
              {#snippet trigger()}
                <span>{formatDurationMs(node.durationMs)}</span>
              {/snippet}
            </InfoPopover>
          </div>
        </li>
      {/each}
    </ul>
  </div>
{/if}

<style>
  .truncation-banner {
    margin-bottom: var(--space-tight);
  }
  .waterfall {
    overflow-x: auto;
    padding: 0;
  }
  .waterfall-header,
  .waterfall-row {
    display: grid;
    grid-template-columns: minmax(15rem, 2fr) minmax(5.5rem, auto) minmax(14rem, 2.5fr) minmax(5rem, auto);
    align-items: center;
    gap: 0.75rem;
    padding: 0.5rem 0.875rem;
  }
  .waterfall-header {
    border-bottom: 1px solid var(--border);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
  }
  .waterfall-rows {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .waterfall-row {
    border-bottom: 1px solid var(--border-hairline);
    transition: background var(--duration-press) var(--ease-out);
  }
  .waterfall-row:last-child {
    border-bottom: none;
  }
  .waterfall-row:hover {
    background: var(--surface-hover);
  }
  .waterfall-row.selected {
    background: var(--surface-selected);
    box-shadow: inset 3px 0 0 var(--focus);
  }
  .waterfall-row.error-row {
    background: var(--danger-soft);
  }
  .waterfall-row.error-row.selected {
    box-shadow: inset 3px 0 0 var(--danger);
  }
  .col-label {
    display: flex;
    align-items: center;
    gap: 0.35rem;
    min-width: 0;
  }
  .toggle-btn {
    flex: 0 0 auto;
    width: 1.35rem;
    height: 1.35rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    line-height: 1;
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }
  .toggle-btn:hover {
    color: var(--foreground);
    border-color: var(--border-selected);
  }
  .leaf-spacer {
    flex: 0 0 1.35rem;
  }
  .row-select {
    flex: 1 1 auto;
    min-width: 0;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    border: none;
    background: transparent;
    padding: 0.15rem 0;
    color: inherit;
    text-align: left;
    cursor: pointer;
    font: inherit;
  }
  .row-select:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
    border-radius: var(--radius-item);
  }
  .kind-tag {
    flex: 0 0 auto;
    padding: 0.1rem 0.35rem;
    border-radius: var(--radius-item);
    border: 1px solid var(--border);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    letter-spacing: 0.02em;
  }
  .kind-tag.request-tag {
    border-color: var(--border-selected);
    color: var(--foreground);
  }
  .node-titles {
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .node-label {
    font-size: var(--text-body-sm);
    font-weight: 500;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .node-sublabel {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .orphan-tag {
    flex: 0 0 auto;
    padding: 0.05rem 0.35rem;
    border-radius: var(--radius-pill);
    background: var(--warning-soft);
    color: var(--warning);
    font-size: 0.6875rem;
  }
  .col-label :global(.orphan-trigger) {
    flex: 0 0 auto;
  }
  .col-duration :global(.duration-trigger) {
    text-decoration: underline dotted var(--border-selected);
    text-underline-offset: 0.18em;
  }
  .col-status {
    display: flex;
    align-items: center;
  }
  .col-timeline {
    min-width: 0;
  }
  .ruler {
    position: relative;
    height: 1rem;
  }
  .tick {
    position: absolute;
    top: 0;
    transform: translateX(-50%);
    white-space: nowrap;
  }
  .tick:first-child {
    transform: none;
  }
  .tick:last-child {
    transform: translateX(-100%);
  }
  .bar-track {
    position: relative;
    height: 0.75rem;
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    overflow: hidden;
  }
  .bar-fill {
    position: absolute;
    top: 0;
    bottom: 0;
    min-width: 4px;
    border-radius: var(--radius-item);
    background: var(--chart);
  }
  .bar-fill.bar-request {
    background: var(--success);
  }
  .bar-fill.bar-warning {
    background: var(--warning);
  }
  .bar-fill.bar-error {
    background: var(--danger);
  }
  .col-duration {
    text-align: right;
    font-size: var(--text-control-sm);
    color: var(--foreground-muted);
    white-space: nowrap;
  }
  @media (max-width: 48rem) {
    .waterfall-header {
      display: none;
    }
    .waterfall-row {
      grid-template-columns: 1fr auto;
      gap: 0.35rem 0.5rem;
    }
    .col-timeline {
      grid-column: 1 / -1;
    }
  }
</style>
