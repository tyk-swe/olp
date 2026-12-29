<script lang="ts">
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
    <table class="diff-table">
      <caption class="sr-only">Audit field changes</caption>
      <thead>
        <tr>
          <th scope="col">Field</th>
          <th scope="col">Change</th>
          <th scope="col">Before</th>
          <th scope="col">After</th>
        </tr>
      </thead>
      <tbody>
        {#each entries as entry (entry.key)}
          {@const removed = entry.status === 'removed' || entry.status === 'changed'}
          {@const added = entry.status === 'added' || entry.status === 'changed'}
          <tr class={`diff-entry diff-${entry.status}`}>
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
          </tr>
        {/each}
      </tbody>
    </table>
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
  .diff-table {
    width: 100%;
    table-layout: fixed;
    border-collapse: collapse;
    font-size: var(--text-control-sm);
  }
  th,
  td {
    padding: 0.45rem 0.65rem;
    text-align: start;
    vertical-align: top;
    overflow-wrap: anywhere;
  }
  th {
    font-weight: 600;
  }
  thead th {
    color: var(--foreground-muted);
    border-bottom: 1px solid var(--border);
  }
  thead th:first-child {
    width: 22%;
  }
  thead th:nth-child(2) {
    width: 8rem;
  }
  .diff-entry + .diff-entry {
    border-top: 1px solid var(--border-hairline);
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
    .diff-table,
    tbody {
      display: block;
    }
    thead {
      position: absolute;
      width: 1px;
      height: 1px;
      clip-path: inset(50%);
      overflow: hidden;
    }
    .diff-entry {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      align-items: center;
      border: 1px solid var(--border);
      border-radius: var(--radius-field);
      background: var(--surface);
      overflow: hidden;
    }
    .diff-entry + .diff-entry {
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
    .diff-changed :is(.added, .removed) {
      border-inline-start: 3px double Highlight;
    }
  }
</style>
