<script lang="ts">
  import { resolve } from '$app/paths';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge, {
    type StatusTone
  } from '#lib/components/StatusBadge.svelte';
  import { formatBudget, formatDate } from '#lib/format.js';
  import {
    budgetState,
    budgetStateLabel
  } from '#lib/features/access/api-keys/budgetPresentation.js';
  import { currentBudgetLimit } from '#lib/features/budgets/index.js';
  import {
    isApiKeyExpired,
    isApiKeyUsable
  } from '#lib/features/access/api-keys/apiKeyLifecycle.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';

  let {
    items,
    canManage,
    limitsEnforced,
    gatewayAvailable,
    busy,
    busyKey,
    refreshing = false,
    onRotate,
    onPause,
    onResume,
    onRevoke
  }: {
    items: ApiKey[];
    canManage: boolean;
    limitsEnforced: boolean;
    gatewayAvailable: boolean;
    busy: boolean;
    busyKey: string;
    refreshing?: boolean;
    onRotate: (key: ApiKey) => void;
    onPause: (key: ApiKey) => void;
    onResume: (key: ApiKey) => void;
    onRevoke: (key: ApiKey) => void;
  } = $props();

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
      <thead>
        <tr>
          <th>Name / lookup ID</th><th>Status</th><th>Scope</th><th>
            Limits
          </th><th>Budget</th><th>Creator / created</th><th>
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
            <td>
              <strong>{key.name}</strong><br /><code>{key.lookup_id}</code><br
              /><small>{key.project_name ?? 'Installation-wide'}</small>
            </td>
            <td>
              <StatusBadge {...status(key)} /><br /><small>
                {key.expires_at
                  ? `Expires ${formatDate(key.expires_at)}`
                  : 'No expiry'}
              </small><br /><small>
                {key.rotated_at
                  ? `Rotated ${formatDate(key.rotated_at)}`
                  : 'Never rotated'}
              </small>
              {#if key.rotation_due_at}<br /><small>
                  Rotation due {formatDate(key.rotation_due_at)}
                </small>{/if}
              {#each key.active_overlaps ?? [] as overlap (overlap.lookup_id)}<br
                /><small>
                  Previous {overlap.lookup_id} valid until {formatDate(
                    overlap.expires_at
                  )}
                </small>{/each}
            </td>
            <td>
              {key.scopes.join(', ') || 'None'}<br />
              {#if key.allowed_routes.length}<small>
                  {key.allowed_routes.join(', ')}
                </small>{/if}
              {#if key.allowed_route_groups?.length}{#if key.allowed_routes.length}<br
                  />{/if}<small>
                  Groups: {key.allowed_route_groups.join(', ')}
                </small>
              {:else if !key.allowed_routes.length}<small>
                  All routes
                </small>{/if}
            </td>
            <td>
              <small>
                {rates.requests_per_minute
                  ? `${rates.requests_per_minute} RPM`
                  : 'Unlimited RPM'}<br />{rates.tokens_per_minute
                  ? `${rates.tokens_per_minute} TPM`
                  : 'Unlimited TPM'} · {rates.max_concurrency
                  ? `${rates.max_concurrency} concurrent`
                  : 'unlimited concurrency'}
              </small>
            </td>
            <td>
              {#if !limitsEnforced || budget === 'policy'}<small>
                  Saved policy · not enforced
                </small>
              {:else if currentBudgetLimit(key.budget.daily) !== null || currentBudgetLimit(key.budget.monthly) !== null || currentBudgetLimit(key.budget.weekly) != null}
                <small>
                  {#if currentBudgetLimit(key.budget.daily) !== null}Daily {formatBudget(
                      key.budget.daily.accrued
                    )} / {formatBudget(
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
                    )} / {formatBudget(
                      currentBudgetLimit(key.budget.monthly)
                    )}{/if}
                </small>
                {#if budget === 'exhausted' || budget === 'unknown'}<br
                  /><StatusBadge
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
                {#if gatewayAvailable}<a
                    class="button button-secondary button-sm"
                    href={resolve(`usage?api_key_id=${key.id}`)}
                    aria-label={`Usage for ${key.name}`}
                  >
                    Usage
                  </a>
                {/if}

                <a
                  class="button button-secondary button-sm"
                  href={resolve(`keys/${key.id}`)}
                >
                  {canManage && usable && !key.workload_issuer_id
                    ? 'Edit'
                    : 'View'}
                </a>{#if canManage && usable}{#if key.paused_at}<button
                      class="button button-secondary button-sm"
                      type="button"
                      onclick={() => onResume(key)}
                      disabled={busy}
                    >
                      {busyKey === `resume-${key.id}` ? 'Resuming…' : 'Resume'}
                    </button>{:else}<button
                      class="button button-secondary button-sm"
                      type="button"
                      onclick={() => onPause(key)}
                      disabled={busy}
                    >
                      {busyKey === `pause-${key.id}` ? 'Pausing…' : 'Pause'}
                    </button>{/if}{/if}{#if canManage && !key.revoked_at}{#if usable && !key.workload_issuer_id}<button
                      class="button button-secondary button-sm"
                      type="button"
                      onclick={() => onRotate(key)}
                      disabled={busy}
                    >
                      {busyKey === `rotate-${key.id}` ? 'Rotating…' : 'Rotate'}
                    </button>{/if}<button
                    class="button button-danger button-sm"
                    type="button"
                    onclick={() => onRevoke(key)}
                    disabled={busy}
                  >
                    {busyKey === `revoke-${key.id}` ? 'Revoking…' : 'Revoke'}
                  </button>{/if}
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

  code {
    font-size: var(--text-caption);
  }

  td small {
    color: var(--foreground-muted);
  }

  .row-actions {
    display: flex;
    justify-content: flex-end;
    gap: var(--space-tight);
  }
</style>
