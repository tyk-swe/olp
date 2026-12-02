<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CodeAccount } from '#lib/features/code-mode/api.js';
  import AccountDrainControl from './AccountDrainControl.svelte';
  import { shortId, type CodeDirectory } from './inventory';
  import {
    accountStatusBadge,
    adapterLabel,
    allowanceShortSummary
  } from './presentation';

  let {
    items,
    directory,
    allowed,
    busy,
    onEdit,
    onInspect
  }: {
    items: CodeAccount[];
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onEdit: (account: CodeAccount) => void;
    onInspect: (account: CodeAccount) => void;
  } = $props();
</script>

<ScrollTable label="Subscription accounts table" {busy}>
  <table class="data-table">
    <thead>
      <tr>
        <th>Account</th>
        <th>Subscription</th>
        <th>Status</th>
        <th>Health & allowance</th>
        <th>Models</th>
        <th><span class="sr-only">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each items as account (account.id)}
        {@const status = accountStatusBadge(account)}
        {@const providerName = directory.providers.get(account.provider_id)}
        <tr>
          <td>
            <strong>{account.name}</strong>
            <br />
            <small class="muted">
              {providerName ?? shortId(account.provider_id)}
            </small>
          </td>
          <td>
            <span class="badge">{adapterLabel(account.adapter)}</span>
          </td>
          <td>
            <StatusBadge label={status.label} tone={status.tone} />
          </td>
          <td>
            <span>{allowanceShortSummary(account)}</span>
            {#if account.remaining_pins > 0}
              <br />
              <small class="muted">
                {account.remaining_pins} active
                {account.remaining_pins === 1 ? 'pin' : 'pins'}
              </small>
            {/if}
          </td>
          <td>
            <div class="models">
              {#each account.models.slice(0, 3) as model (model)}
                <code class="model-pill">{model}</code>
              {/each}
              {#if account.models.length > 3}
                <span class="muted">+{account.models.length - 3} more</span>
              {/if}
            </div>
          </td>
          <td>
            <div class="row-actions">
              {#if allowed}
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => onEdit(account)}
                >
                  Edit
                </button>
                <AccountDrainControl {account} disabled={busy} />
              {/if}
              <button
                class="button button-quiet button-sm"
                type="button"
                onclick={() => onInspect(account)}
              >
                Details
              </button>
            </div>
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</ScrollTable>

<style>
  .models {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
  }

  .model-pill {
    padding: 0.1rem 0.45rem;
    border-radius: var(--radius-field);
    background: var(--surface-hover);
    font-size: var(--text-caption);
  }

  .row-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.375rem;
  }

  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
