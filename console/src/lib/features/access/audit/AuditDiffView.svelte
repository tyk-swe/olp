<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';

  const changes = {
    added: { label: 'Added', tone: 'success' },
    removed: { label: 'Removed', tone: 'danger' },
    changed: { label: 'Changed', tone: 'warning' },
    unchanged: { label: 'Unchanged', tone: 'neutral' }
  } as const;

  type JsonObject = Record<string, unknown> | null | undefined;

  let { before, after }: { before: JsonObject; after: JsonObject } = $props();

  type DiffEntry = { key: string; before: string; after: string; status: keyof typeof changes };

  function formatValue(value: unknown): string {
    if (value === undefined) return '—';
    if (value === null) return 'null';
    if (typeof value === 'string') return value;
    if (typeof value === 'number' || typeof value === 'boolean') return String(value);
    return JSON.stringify(value, null, 2);
  }

  const entries = $derived.by((): DiffEntry[] => {
    const beforeObj = before && typeof before === 'object' ? before : {};
    const afterObj = after && typeof after === 'object' ? after : {};
    const keys = [...new Set([...Object.keys(beforeObj), ...Object.keys(afterObj)])].sort();
    return keys.map((key) => {
      const hasBefore = Object.prototype.hasOwnProperty.call(beforeObj, key);
      const hasAfter = Object.prototype.hasOwnProperty.call(afterObj, key);
      const beforeText = hasBefore ? formatValue(beforeObj[key]) : '—';
      const afterText = hasAfter ? formatValue(afterObj[key]) : '—';
      const status: DiffEntry['status'] =
        !hasBefore && hasAfter
          ? 'added'
          : hasBefore && !hasAfter
            ? 'removed'
            : JSON.stringify(beforeObj[key]) === JSON.stringify(afterObj[key])
              ? 'unchanged'
              : 'changed';
      return { key, before: beforeText, after: afterText, status };
    });
  });
</script>

<div class="diff-viewer" role="region" aria-label="Change diff">
  {#if entries.length === 0}
    <p class="diff-empty">No structured field changes recorded.</p>
  {:else}
    <QueryTable
      rows={entries}
      key={(entry) => entry.key}
      label="Audit field changes"
      tableClass="diff-table"
      rowClass={(entry) => `diff-entry diff-${entry.status}`}
      columns={['Field', 'Change', 'Before', 'After']}
    >
      {#snippet row(entry)}
        {@const removed = entry.status === 'removed' || entry.status === 'changed'}
        {@const added = entry.status === 'added' || entry.status === 'changed'}
        <th scope="row" class="mono">{entry.key}</th>
        <td><StatusBadge {...changes[entry.status]} /></td>
        <td class="diff-before" class:removed>
          <span class="diff-side-label" aria-hidden="true">Before</span>
          <pre class="mono">{#if removed}<span aria-hidden="true">- </span>{/if}{entry.before}</pre>
        </td>
        <td class="diff-after" class:added>
          <span class="diff-side-label" aria-hidden="true">After</span>
          <pre class="mono">{#if added}<span aria-hidden="true">+ </span>{/if}{entry.after}</pre>
        </td>
      {/snippet}
    </QueryTable>
  {/if}
</div>

<style>
  .diff-viewer {
    padding: 0.75rem 1rem;
    background: var(--surface-subtle);
    border-top: 1px solid var(--border);
  }
  .diff-empty {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .diff-viewer :global(.scroll-table) {
    margin-top: 0;
  }
  .diff-viewer :global(.diff-table) {
    table-layout: fixed;
    font-size: var(--text-control-sm);
  }
  .diff-viewer :is(th, td) {
    padding: 0.45rem 0.65rem;
    vertical-align: top;
    overflow-wrap: anywhere;
  }
  .diff-viewer :global(thead th:first-child) {
    width: 22%;
  }
  .diff-viewer :global(thead th:nth-child(2)) {
    width: 8rem;
  }
  .diff-side-label {
    display: none;
  }
  pre {
    margin: 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-size: inherit;
  }
  .added {
    background: color-mix(in srgb, var(--success) 10%, transparent);
  }
  .removed {
    background: color-mix(in srgb, var(--danger) 10%, transparent);
  }
  @media (max-width: 40rem) {
    .diff-viewer {
      padding: 0.75rem;
    }
    .diff-viewer :global(.diff-table),
    .diff-viewer :global(tbody) {
      display: block;
    }
    .diff-viewer :global(thead) {
      position: absolute;
      width: 1px;
      height: 1px;
      clip-path: inset(50%);
      overflow: hidden;
    }
    .diff-viewer :global(.diff-entry) {
      height: auto;
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      align-items: center;
      border: 1px solid var(--border);
      border-radius: var(--radius-field);
      background: var(--surface);
      overflow: hidden;
    }
    .diff-viewer :global(.diff-entry + .diff-entry) {
      margin-top: 0.75rem;
    }
    .diff-before,
    .diff-after {
      grid-column: 1 / -1;
      border-top: 1px solid var(--border-hairline);
    }
    .diff-side-label {
      display: block;
      color: var(--foreground-muted);
      font-weight: 600;
    }
  }
  @media (forced-colors: active) {
    .added {
      border-inline-start: 3px solid Highlight;
    }
    .removed {
      border-inline-start: 3px dashed CanvasText;
    }
    :global(.diff-changed) :is(.added, .removed) {
      border-inline-start: 3px double Highlight;
    }
  }
</style>
