<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import Switch from '#lib/components/Switch.svelte';
  import { diffLines, type DiffLine } from '#lib/lineDiff.js';

  type JsonObject = Record<string, unknown> | null | undefined;

  let { before, after }: { before: JsonObject; after: JsonObject } = $props();

  type DiffStatus = 'added' | 'removed' | 'changed' | 'unchanged';

  type DiffEntry = {
    key: string;
    before: string;
    after: string;
    status: DiffStatus;
    multiline: boolean;
    leftLines: DiffLine[];
    rightLines: DiffLine[];
  };

  const STATUS_BADGE: Record<DiffStatus, { label: string; tone: StatusTone }> = {
    added: { label: 'Added', tone: 'success' },
    removed: { label: 'Removed', tone: 'danger' },
    changed: { label: 'Modified', tone: 'warning' },
    unchanged: { label: 'Unchanged', tone: 'neutral' }
  };

  const toggleId = $props.id();
  let changedOnly = $state(true);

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
      const status: DiffStatus =
        !hasBefore && hasAfter
          ? 'added'
          : hasBefore && !hasAfter
            ? 'removed'
            : JSON.stringify(beforeObj[key]) === JSON.stringify(afterObj[key])
              ? 'unchanged'
              : 'changed';
      const multiline = status === 'changed' && (beforeText.includes('\n') || afterText.includes('\n'));
      const lines = multiline ? diffLines(beforeText, afterText) : { left: [], right: [] };
      return {
        key,
        before: beforeText,
        after: afterText,
        status,
        multiline,
        leftLines: lines.left,
        rightLines: lines.right
      };
    });
  });

  const changedCount = $derived(entries.filter((entry) => entry.status !== 'unchanged').length);
  const unchangedCount = $derived(entries.length - changedCount);
  const visibleEntries = $derived(changedOnly ? entries.filter((entry) => entry.status !== 'unchanged') : entries);
</script>

<div class="diff-viewer" role="region" aria-label="Change diff">
  {#if entries.length === 0}
    <p class="diff-empty">No structured field changes recorded.</p>
  {:else}
    <div class="diff-card">
      <div class="diff-toolbar">
        <span class="diff-summary">{changedCount} changed · {unchangedCount} unchanged</span>
        <label class="diff-toggle" for={toggleId}>
          <span>Changed only</span>
          <Switch id={toggleId} checked={changedOnly} onChange={(next) => (changedOnly = next)} />
        </label>
      </div>
      {#if visibleEntries.length === 0}
        <div class="diff-all-unchanged">
          <p class="diff-empty">All {unchangedCount} {unchangedCount === 1 ? 'field is' : 'fields are'} unchanged.</p>
          <Button variant="quiet" small onclick={() => (changedOnly = false)}>Show unchanged fields</Button>
        </div>
      {:else}
        <div class="diff-grid">
          <div class="diff-head">Field</div>
          <div class="diff-head diff-col-sep">Before</div>
          <div class="diff-head diff-col-sep">After</div>
          {#each visibleEntries as entry (entry.key)}
            {@const badge = STATUS_BADGE[entry.status]}
            <div class="diff-key">
              <span class="diff-key-name mono">{entry.key}</span>
              <StatusBadge label={badge.label} tone={badge.tone} />
            </div>
            {#if entry.multiline}
              <div class="diff-before diff-col-sep diff-multiline">
                <pre class="diff-pre">{#each entry.leftLines as line, idx (idx)}<span
                      class={['diff-line', line.status === 'removed' && 'is-removed']}
                      >{line.status === 'removed' ? '- ' : '  '}{line.text}</span
                    >{/each}</pre>
              </div>
              <div class="diff-after diff-col-sep diff-multiline">
                <pre class="diff-pre">{#each entry.rightLines as line, idx (idx)}<span
                      class={['diff-line', line.status === 'added' && 'is-added']}
                      >{line.status === 'added' ? '+ ' : '  '}{line.text}</span
                    >{/each}</pre>
              </div>
            {:else}
              <div class={['diff-before', 'diff-col-sep', `diff-${entry.status}`]}>
                <pre class="mono">{entry.before}</pre>
              </div>
              <div class={['diff-after', 'diff-col-sep', `diff-${entry.status}`]}>
                <pre class="mono">{entry.after}</pre>
              </div>
            {/if}
          {/each}
        </div>
      {/if}
    </div>
  {/if}
</div>

<style>
  .diff-viewer {
    padding: 0.75rem 1rem;
    background: var(--surface-subtle);
    border-top: 1px solid var(--border);
  }

  .diff-card {
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
    overflow: hidden;
  }

  .diff-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    padding: 0.5rem 0.75rem;
    background: var(--surface-subtle);
    border-bottom: 1px solid var(--border);
  }

  .diff-summary {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
  }

  .diff-toggle {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    color: var(--foreground);
    font-size: var(--text-caption);
    font-weight: 500;
    cursor: pointer;
    user-select: none;
  }

  .diff-all-unchanged {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    padding: 0.75rem;
  }

  .diff-empty {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .diff-grid {
    display: grid;
    grid-template-columns: minmax(11rem, 15rem) minmax(0, 1fr) minmax(0, 1fr);
    font-size: var(--text-caption);
  }

  .diff-head,
  .diff-key,
  .diff-before,
  .diff-after {
    padding: 0.5rem 0.75rem;
    border-bottom: 1px solid var(--border-hairline);
    min-width: 0;
  }

  .diff-col-sep {
    border-left: 1px solid var(--border-hairline);
  }

  .diff-head {
    color: var(--foreground-muted);
    font-weight: 600;
    background: var(--surface);
    border-bottom-color: var(--border);
  }

  .diff-key {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    gap: 0.375rem 0.5rem;
    font-weight: 600;
  }

  .diff-key-name {
    word-break: break-word;
  }

  .diff-grid pre {
    margin: 0;
    white-space: pre-wrap;
    word-break: break-word;
    font-size: inherit;
  }

  .diff-multiline {
    padding: 0.375rem 0;
  }

  .diff-pre {
    font-family: var(--font-mono);
    line-height: 1.5;
  }

  .diff-line {
    display: block;
    padding: 0.0625rem 0.75rem;
  }

  .diff-line.is-added {
    background: var(--success-soft);
    color: var(--success);
  }

  .diff-line.is-removed {
    background: var(--danger-soft);
    color: var(--danger);
  }

  .diff-after.diff-changed,
  .diff-after.diff-added {
    background: var(--success-soft);
    color: var(--success);
  }

  .diff-before.diff-changed,
  .diff-before.diff-removed {
    background: var(--danger-soft);
    color: var(--danger);
  }

  .diff-before.diff-added,
  .diff-after.diff-removed {
    color: var(--foreground-muted);
  }
</style>
