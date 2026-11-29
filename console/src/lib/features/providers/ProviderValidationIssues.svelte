<script lang="ts">
  import type { FieldIssue } from '#lib/management/http.js';
  import { stateTitle } from '#lib/format.js';

  let { issues }: { issues: FieldIssue[] } = $props();
</script>

{#if issues.length}
  <ul class="field-issues">
    {#each issues as issue (`${issue.field}:${issue.message}`)}
      <li>
        <strong>{stateTitle(issue.field)}</strong>
        {issue.message}{#if issue.code}<code>{issue.code}</code>{/if}
      </li>
    {/each}
  </ul>
{/if}

<style>
  .field-issues {
    margin: 0.5rem 0 0;
    padding-left: 1.1rem;
    list-style: disc;
  }
  .field-issues li {
    margin-top: 0.2rem;
  }
  code {
    margin-left: 0.35rem;
    padding: 0.05rem 0.3rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    font-size: var(--text-caption);
  }
</style>
