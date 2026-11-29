<script lang="ts">
  import { fidelityLabel } from '#lib/features/routes/routeFidelity.js';
  import { stateTitle } from '#lib/format.js';
  import type { RouteRevisionDiff } from './api.js';

  const { diff }: { diff: RouteRevisionDiff } = $props();
  const revisionDiff = $derived(diff);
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
          revisionDiff.routing_policy_changed && 'routing policy'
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
      <p>
        Review client, continuation, mutation-policy, and state obligations
        before using the changed route.
      </p>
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
      </ul>{/if}{#if revisionDiff.targets_removed.length}<strong>
        Removed
      </strong>
      <ul>
        {#each revisionDiff.targets_removed as item (item)}<li>
            <code>{item}</code>
          </li>{/each}
      </ul>{/if}{#if revisionDiff.targets_changed.length}<strong>
        Changed
      </strong>
      <ul>
        {#each revisionDiff.targets_changed as item (item)}<li>
            <code>{item}</code>
          </li>{/each}
      </ul>{/if}{#if !revisionDiff.targets_added.length && !revisionDiff.targets_removed.length && !revisionDiff.targets_changed.length}<strong>
        None
      </strong>{/if}
  </article>
  {#if revisionDiff.routing_policy_changed}<article class="card policy-diff">
      <h3>Routing policy changes</h3>
      <details open>
        <summary>Before (revision {revisionDiff.from_revision})</summary>
        <pre class="code-block">{JSON.stringify(
            revisionDiff.routing_policy_before,
            null,
            2
          )}</pre>
      </details>
      <details open>
        <summary>After (revision {revisionDiff.to_revision})</summary>
        <pre class="code-block">{JSON.stringify(
            revisionDiff.routing_policy_after,
            null,
            2
          )}</pre>
      </details>
    </article>{/if}
</section>

<style>
  .diff-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(16rem, 100%), 1fr));
    gap: var(--space);
    margin-top: var(--space);
  }
  article {
    display: grid;
    align-content: start;
    gap: 0.5rem;
    min-width: 0;
    padding: var(--pad-card);
    overflow-wrap: anywhere;
  }
  .policy-diff {
    grid-column: 1 / -1;
  }
</style>
