<script lang="ts">
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import { fidelityLabel } from '#lib/features/routes/drafts/routeFidelity.js';
  import { stateTitle } from '#lib/format.js';
  import type { RouteRevisionDiff } from './revisionApi.js';

  const { diff }: { diff: RouteRevisionDiff } = $props();
  const revisionDiff = $derived(diff);
  const changedSnapshots = $derived(
    (['routing_policy', 'behavior'] as const).filter((field) => revisionDiff[`${field}_changed`])
  );
</script>

<section class="diff-grid" aria-label="Revision differences">
  <article class="card">
    <h3>Route settings</h3>
    <strong>
      {stateTitle(
        [
          revisionDiff.slug_changed && 'slug',
          revisionDiff.timeout_changed && 'deadline',
          revisionDiff.max_attempts_changed && 'attempts',
          revisionDiff.fidelity_changed && 'fidelity',
          ...changedSnapshots
        ]
          .filter(Boolean)
          .join(', ') || 'unchanged'
      )}
    </strong>
  </article>
  {#if revisionDiff.fidelity_changed}
    <article class="card">
      <h3>Fidelity</h3>
      <strong>
        {fidelityLabel(revisionDiff.fidelity_before)} to
        {fidelityLabel(revisionDiff.fidelity_after)}
      </strong>
    </article>
  {/if}
  <article class="card">
    <h3>Operations added</h3>
    {#if revisionDiff.operations_added.length}<ul>
        {#each revisionDiff.operations_added as item (item)}<li>
            <code>{item}</code>
          </li>{/each}
      </ul>{:else}<strong>None</strong>{/if}
    <h3>Operations removed</h3>
    {#if revisionDiff.operations_removed.length}<ul>
        {#each revisionDiff.operations_removed as item (item)}<li>
            <code>{item}</code>
          </li>{/each}
      </ul>{:else}<strong>None</strong>{/if}
  </article>
  <article class="card">
    <h3>Target changes</h3>
    {#if revisionDiff.targets_added.length}<strong>Added</strong>
      <ul>
        {#each revisionDiff.targets_added as item (item)}<li>
            <code>{item}</code>
          </li>{/each}
      </ul>{/if}{#if revisionDiff.targets_removed.length}<strong> Removed </strong>
      <ul>
        {#each revisionDiff.targets_removed as item (item)}<li>
            <code>{item}</code>
          </li>{/each}
      </ul>{/if}{#if revisionDiff.targets_changed.length}<strong> Changed </strong>
      <ul>
        {#each revisionDiff.targets_changed as item (item)}<li>
            <code>{item}</code>
          </li>{/each}
      </ul>{/if}{#if !revisionDiff.targets_added.length && !revisionDiff.targets_removed.length && !revisionDiff.targets_changed.length}<strong>
        None
      </strong>{/if}
  </article>
  {#each changedSnapshots as field (field)}
    <article class="card snapshot-diff">
      <h3>{stateTitle(field)} changes</h3>
      <details open>
        <summary>Before (revision {revisionDiff.from_revision})</summary>
        <CodeBlock label={`${stateTitle(field)} before (revision ${revisionDiff.from_revision})`}>
          {JSON.stringify(revisionDiff[`${field}_before`], null, 2)}
        </CodeBlock>
      </details>
      <details open>
        <summary>After (revision {revisionDiff.to_revision})</summary>
        <CodeBlock label={`${stateTitle(field)} after (revision ${revisionDiff.to_revision})`}>
          {JSON.stringify(revisionDiff[`${field}_after`], null, 2)}
        </CodeBlock>
      </details>
    </article>
  {/each}
</section>

<style>
  .diff-grid,
  .snapshot-diff {
    display: flex;
    flex-wrap: wrap;
  }
  .diff-grid {
    gap: var(--space);
    margin-top: var(--space);
  }
  article {
    display: grid;
    flex: 1 1 16rem;
    align-content: start;
    gap: 0.5rem;
    min-width: 0;
    padding: var(--pad-card);
    overflow-wrap: anywhere;
  }
  .snapshot-diff,
  .snapshot-diff h3 {
    flex-basis: 100%;
  }
  .snapshot-diff details {
    flex: 1 1 22rem;
    min-width: 0;
  }
</style>
