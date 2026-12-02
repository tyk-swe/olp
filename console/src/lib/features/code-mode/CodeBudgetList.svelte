<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CodeBudget } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import { tokenCount } from './presentation';

  let {
    items,
    directory,
    allowed,
    busy,
    onEdit
  }: {
    items: CodeBudget[];
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onEdit: (budget: CodeBudget) => void;
  } = $props();
</script>

<ScrollTable label="Token budgets table" {busy}>
  <table class="data-table">
    <thead>
      <tr>
        <th>Scope</th>
        <th>Daily limit (UTC)</th>
        <th>Monthly limit (UTC)</th>
        <th>Status</th>
        <th><span class="sr-only">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each items as budget (budget.id)}
        {@const route = budget.route_id
          ? directory.routes.get(budget.route_id)
          : undefined}
        {@const keyName = budget.api_key_id
          ? directory.keys.get(budget.api_key_id)
          : undefined}
        <tr>
          <td>
            <strong>
              {budget.route_id
                ? route
                  ? `/code/${route.slug}`
                  : shortId(budget.route_id)
                : 'All project routes'}
            </strong>
            <br />
            <small class="muted">
              {budget.api_key_id
                ? (keyName ?? shortId(budget.api_key_id))
                : 'All project keys'}
            </small>
          </td>
          <td>
            {budget.daily_tokens == null
              ? 'No cap'
              : `${tokenCount(budget.daily_tokens)} tokens`}
          </td>
          <td>
            {budget.monthly_tokens == null
              ? 'No cap'
              : `${tokenCount(budget.monthly_tokens)} tokens`}
          </td>
          <td>
            <StatusBadge
              label={budget.enabled ? 'Enabled' : 'Disabled'}
              tone={budget.enabled ? 'success' : 'neutral'}
            />
          </td>
          <td>
            {#if allowed}
              <div class="row-actions">
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => onEdit(budget)}
                >
                  Edit
                </button>
              </div>
            {/if}
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</ScrollTable>

<style>
  .row-actions {
    display: flex;
    justify-content: flex-end;
  }

  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
