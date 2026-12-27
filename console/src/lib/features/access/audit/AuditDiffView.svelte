<script lang="ts">
  type JsonObject = Record<string, unknown> | null | undefined;

  let { before, after }: { before: JsonObject; after: JsonObject } = $props();

  type DiffEntry = {
    key: string;
    before: string;
    after: string;
    status: 'added' | 'removed' | 'changed' | 'unchanged';
  };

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
    <div class="diff-grid">
      <div class="diff-head">Field</div>
      <div class="diff-head">Before</div>
      <div class="diff-head">After</div>
      {#each entries as entry (entry.key)}
        <div class={`diff-entry diff-${entry.status}`}>
          <div class={`diff-key mono diff-${entry.status}`}>{entry.key}</div>
          <div class={`diff-before diff-${entry.status}`}>
            <span class="diff-side-label">Before</span>
            <pre class="mono">{entry.before}</pre>
          </div>
          <div class={`diff-after diff-${entry.status}`}>
            <span class="diff-side-label">After</span>
            <pre class="mono">{entry.after}</pre>
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .diff-viewer {
    padding: 0.75rem 1rem;
    background: var(--surface-subtle, var(--surface));
    border-top: 1px solid var(--border);
  }

  .diff-empty {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .diff-grid {
    display: grid;
    grid-template-columns: minmax(10rem, 14rem) minmax(0, 1fr) minmax(0, 1fr);
    font-size: var(--text-caption);
  }

  .diff-entry {
    display: contents;
  }

  .diff-head,
  .diff-key,
  .diff-before,
  .diff-after {
    padding: 0.35rem 0.6rem;
    border-bottom: 1px solid var(--border);
    min-width: 0;
  }

  .diff-head {
    color: var(--foreground-muted);
    font-weight: 600;
  }

  .diff-key {
    font-weight: 600;
    word-break: break-word;
  }

  .diff-side-label {
    display: none;
  }

  .diff-grid pre {
    margin: 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    word-break: break-word;
    font-size: inherit;
  }

  .diff-after.diff-changed,
  .diff-after.diff-added {
    background: color-mix(in srgb, var(--success, #16a34a) 10%, transparent);
  }

  .diff-before.diff-changed,
  .diff-before.diff-removed {
    background: color-mix(in srgb, var(--danger, #dc2626) 10%, transparent);
  }

  @media (max-width: 40rem) {
    .diff-viewer {
      padding: 0.75rem;
    }

    .diff-grid {
      display: flex;
      flex-direction: column;
      gap: 0.75rem;
    }

    .diff-head {
      display: none;
    }

    .diff-entry {
      display: flex;
      flex-direction: column;
      min-width: 0;
      border: 1px solid var(--border);
      border-radius: var(--radius-field);
      background: var(--surface);
      overflow: hidden;
    }

    .diff-key,
    .diff-before,
    .diff-after {
      padding: 0.45rem 0.65rem;
      border-bottom: 0;
    }

    .diff-key {
      background: var(--surface-subtle);
      border-bottom: 1px solid var(--border);
    }

    .diff-before,
    .diff-after {
      display: flex;
      flex-direction: column;
      gap: 0.25rem;
    }

    .diff-before {
      border-bottom: 1px solid var(--border-hairline);
    }

    .diff-side-label {
      display: block;
      color: var(--foreground-muted);
      font-weight: 600;
      line-height: 1.25;
    }

    .diff-before.diff-changed > .diff-side-label,
    .diff-before.diff-removed > .diff-side-label {
      color: var(--danger);
    }

    .diff-after.diff-changed > .diff-side-label,
    .diff-after.diff-added > .diff-side-label {
      color: var(--success);
    }
  }

  @media (forced-colors: active) {
    .diff-before.diff-changed,
    .diff-before.diff-removed,
    .diff-after.diff-changed,
    .diff-after.diff-added {
      border-inline-start: 3px solid Highlight;
    }

    @media (max-width: 40rem) {
      .diff-entry {
        border-color: CanvasText;
      }
    }
  }
</style>
