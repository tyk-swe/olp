<script lang="ts">
  import Menu from '#lib/components/Menu.svelte';
  import { resolve } from '$app/paths';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { formatBudget, formatDate } from '#lib/format.js';
  import { budgetState, budgetStateLabel } from '#lib/features/access/api-keys/budgetPresentation.js';
  import { currentBudgetLimit } from '#lib/features/budgets/budgetLimit.js';
  import { isApiKeyExpired, isApiKeyUsable } from '#lib/features/access/api-keys/apiKeyLifecycle.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';

  let {
    items,
    canManage,
    limitsEnforced,
    busy,
    busyKey,
    refreshing = false,
    selected = $bindable<string[]>([]),
    onRotate,
    onPause,
    onResume,
    onRevoke
  }: {
    items: ApiKey[];
    canManage: boolean;
    limitsEnforced: boolean;
    busy: boolean;
    busyKey: string;
    refreshing?: boolean;
    selected?: string[];
    onRotate: (key: ApiKey) => void;
    onPause: (key: ApiKey) => void;
    onResume: (key: ApiKey) => void;
    onRevoke: (key: ApiKey) => void;
  } = $props();

  const selectedCountOnPage = $derived(items.filter((item) => selected.includes(item.id)).length);
  const allSelected = $derived(items.length > 0 && selectedCountOnPage === items.length);
  const someSelected = $derived(selectedCountOnPage > 0 && selectedCountOnPage < items.length);

  function toggleAll(checked: boolean) {
    selected = checked ? items.map((item) => item.id) : [];
  }

  function status(key: ApiKey): { label: string; tone: StatusTone } {
    if (key.revoked_at) return { label: 'Revoked', tone: 'danger' };
    if (isApiKeyExpired(key)) return { label: 'Expired', tone: 'warning' };
    if (key.paused_at) return { label: 'Paused', tone: 'warning' };
    return { label: 'Active', tone: 'success' };
  }
</script>

<div class="key-table">
  <ScrollTable label="API keys" busy={refreshing}>
    <table class="data-table">
      <caption class="sr-only">API keys</caption>
      <thead>
        <tr>
          {#if canManage}<th scope="col" class="check">
              <input
                type="checkbox"
                aria-label="Select all API keys on this page"
                disabled={busy || items.length === 0}
                checked={allSelected}
                indeterminate={someSelected}
                onchange={(event) => toggleAll(event.currentTarget.checked)}
              />
            </th>{/if}
          <th scope="col">Name / lookup ID</th><th scope="col">Status</th><th scope="col">Scope</th><th scope="col">
            Limits
          </th><th scope="col">Budget</th><th scope="col"> Creator / created </th><th scope="col">
            <span class="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {#each items as key (key.id)}
          {@const budget = budgetState(key.budget)}
          {@const rates = key.effective_limits ?? key}
          {@const usable = isApiKeyUsable(key)}
          <tr>
            {#if canManage}<td class="check">
                <input
                  type="checkbox"
                  aria-label={`Select ${key.name}`}
                  value={key.id}
                  bind:group={selected}
                  disabled={busy}
                />
              </td>{/if}
            <td>
              <strong>{key.name}</strong><br /><a
                href={resolve(`usage?api_key_id=${key.id}`)}
                aria-label={`Usage for ${key.name}`}
                title="View usage"
              >
                <code>{key.lookup_id}</code>
              </a><br /><small>
                {key.project_name ?? 'Installation-wide'}
              </small>
            </td>
            <td>
              <StatusBadge {...status(key)} /><br /><small>
                {key.expires_at ? `Expires ${formatDate(key.expires_at)}` : 'No expiry'}
              </small><br /><small>
                {key.rotated_at ? `Rotated ${formatDate(key.rotated_at)}` : 'Never rotated'}
              </small>
              {#if key.rotation_due_at}<br /><small>
                  Rotation due {formatDate(key.rotation_due_at)}
                </small>{/if}
              {#each key.active_overlaps ?? [] as overlap (overlap.lookup_id)}<br /><small>
                  Previous {overlap.lookup_id} valid until {formatDate(overlap.expires_at)}
                </small>{/each}
            </td>
            <td>
              {key.scopes.join(', ') || 'None'}<br />
              {#if key.allowed_routes.length}<small>
                  {key.allowed_routes.join(', ')}
                </small>{/if}
              {#if key.allowed_route_groups?.length}{#if key.allowed_routes.length}<br />{/if}<small>
                  Groups: {key.allowed_route_groups.join(', ')}
                </small>
              {:else if !key.allowed_routes.length}<small> All routes </small>{/if}
            </td>
            <td>
              <small>
                {rates.requests_per_minute ? `${rates.requests_per_minute} RPM` : 'Unlimited RPM'}<br
                />{rates.tokens_per_minute ? `${rates.tokens_per_minute} TPM` : 'Unlimited TPM'} · {rates.max_concurrency
                  ? `${rates.max_concurrency} concurrent`
                  : 'unlimited concurrency'}
              </small>
            </td>
            <td>
              {#if !limitsEnforced || budget === 'policy'}<small> Saved policy · not enforced </small>
              {:else if currentBudgetLimit(key.budget.daily) !== null || currentBudgetLimit(key.budget.monthly) !== null || currentBudgetLimit(key.budget.weekly) != null}
                <small>
                  {#if currentBudgetLimit(key.budget.daily) !== null}Daily {formatBudget(key.budget.daily.accrued)} / {formatBudget(
                      currentBudgetLimit(key.budget.daily)
                    )}{/if}
                  {#if key.budget.weekly && currentBudgetLimit(key.budget.weekly) != null}{#if currentBudgetLimit(key.budget.daily) !== null}<br
                      />{/if}Weekly {formatBudget(key.budget.weekly.accrued)} / {formatBudget(
                      currentBudgetLimit(key.budget.weekly)
                    )}{/if}
                  {#if (currentBudgetLimit(key.budget.daily) !== null || currentBudgetLimit(key.budget.weekly) != null) && currentBudgetLimit(key.budget.monthly) !== null}<br
                    />{/if}
                  {#if currentBudgetLimit(key.budget.monthly) !== null}Monthly {formatBudget(
                      key.budget.monthly.accrued
                    )} / {formatBudget(currentBudgetLimit(key.budget.monthly))}{/if}
                </small>
                {#if budget === 'exhausted' || budget === 'unknown'}<br /><StatusBadge
                    label={budgetStateLabel(budget)}
                    tone={budget === 'exhausted' ? 'danger' : 'warning'}
                  />{/if}
              {:else}
                <small>No cost budget</small>
              {/if}
            </td>
            <td>
              <a
                href={`${resolve('keys')}?created_by=${key.created_by}`}
                aria-label={`Review API keys issued by ${key.created_by_email}`}
              >
                {key.created_by_email}
              </a><br /><small>{formatDate(key.created_at)}</small>
            </td>
            <td>
              <div class="row-actions">
                <a class="button button-secondary button-sm" href={resolve(`keys/${key.id}`)}>
                  {canManage && usable && !key.workload_issuer_id ? 'Edit' : 'View'}
                </a>
                <Menu label={`Actions for ${key.name}`}>
                  <a href={resolve(`usage?api_key_id=${key.id}`)}>Usage</a>
                  {#if canManage && usable}
                    {#if key.paused_at}
                      <button type="button" onclick={() => onResume(key)} disabled={busy}>
                        {busyKey === `resume-${key.id}` ? 'Resuming…' : 'Resume'}
                      </button>
                    {:else}
                      <button type="button" onclick={() => onPause(key)} disabled={busy}>
                        {busyKey === `pause-${key.id}` ? 'Pausing…' : 'Pause'}
                      </button>
                    {/if}
                    {#if !key.workload_issuer_id}
                      <button type="button" onclick={() => onRotate(key)} disabled={busy}>
                        {busyKey === `rotate-${key.id}` ? 'Rotating…' : 'Rotate'}
                      </button>
                    {/if}
                  {/if}
                  {#if canManage && !key.revoked_at}
                    <hr />
                    <button type="button" class="danger" onclick={() => onRevoke(key)} disabled={busy}>
                      {busyKey === `revoke-${key.id}` ? 'Revoking…' : 'Revoke'}
                    </button>
                  {/if}
                </Menu>
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</div>

<style>
  .key-table {
    margin-top: 1.5rem;
  }

  .key-table :global(.scroll-table) {
    margin-top: 0;
  }

  .check {
    width: 2.5rem;
  }

  code {
    font-size: var(--text-caption);
  }
</style>
