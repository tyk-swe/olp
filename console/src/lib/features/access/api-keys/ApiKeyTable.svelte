<script lang="ts">
  import Menu from '#lib/components/Menu.svelte';
  import { resolve } from '$app/paths';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { formatBudget, formatDate, stateTitle } from '#lib/format.js';
  import { budgetState, budgetStateLabel } from '#lib/features/access/api-keys/budgetPresentation.js';
  import BudgetStatus from '#lib/features/budgets/BudgetStatus.svelte';
  import { currentBudgetLimit, rolloverText } from '#lib/features/budgets/budgetLimit.js';
  import { isApiKeyExpired, isApiKeyUsable } from '#lib/features/access/api-keys/apiKeyLifecycle.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';

  let {
    items,
    canManage,
    canSelfServe = false,
    currentUserId = '',
    limitsEnforced,
    busy,
    busyKey,
    refreshing = false,
    selected = $bindable<string[]>([]),
    selectAllCheckbox = $bindable<HTMLInputElement | null>(null),
    onRotate,
    onClaimRotatedSecret,
    onPause,
    onResume,
    onRevoke
  }: {
    items: ApiKey[];
    canManage: boolean;
    canSelfServe?: boolean;
    currentUserId?: string;
    limitsEnforced: boolean;
    busy: boolean;
    busyKey: string;
    refreshing?: boolean;
    selected?: string[];
    selectAllCheckbox?: HTMLInputElement | null;
    onRotate: (key: ApiKey) => void;
    onClaimRotatedSecret?: (key: ApiKey) => void;
    onPause: (key: ApiKey) => void;
    onResume: (key: ApiKey) => void;
    onRevoke: (key: ApiKey) => void;
  } = $props();

  function canManageRow(key: ApiKey): boolean {
    if (canManage) return true;
    return (
      canSelfServe &&
      key.personal === true &&
      Boolean(currentUserId) &&
      key.created_by === currentUserId &&
      Boolean(key.project_id) &&
      !key.workload_issuer_id
    );
  }

  const periods = ['daily', 'weekly', 'monthly', 'total'] as const;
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
  {#snippet selectionHeader()}
    <label class="check-target">
      <input
        type="checkbox"
        bind:this={selectAllCheckbox}
        aria-label="Select all API keys on this page"
        disabled={busy || items.length === 0}
        checked={allSelected}
        indeterminate={someSelected}
        onchange={(event) => toggleAll(event.currentTarget.checked)}
      />
    </label>
  {/snippet}
  <QueryTable
    label="API keys"
    caption="API keys"
    busy={refreshing}
    rows={items}
    key={(key) => key.id}
    emptyText="Create an API key to authenticate inference requests."
    columns={[
      ...(canManage ? [{ label: 'Select', class: 'check', header: selectionHeader }] : []),
      'Name / lookup ID',
      'Status',
      'Scope',
      'Limits',
      'Budget',
      'Creator / created',
      { label: 'Actions', hidden: true }
    ]}
  >
    {#snippet row(key)}
      {@const budget = budgetState(key.budget)}
      {@const rates = key.effective_limits ?? key}
      {@const usable = isApiKeyUsable(key)}
      {@const rowEditable = canManageRow(key)}

      {#if canManage}<td class="check">
          <label class="check-target">
            <input
              type="checkbox"
              aria-label={`Select ${key.name}`}
              value={key.id}
              bind:group={selected}
              disabled={busy}
            />
          </label>
        </td>{/if}
      <td>
        <strong>{key.name}</strong><br /><a
          href={resolve(`usage?api_key_id=${key.id}`)}
          aria-label={`${key.lookup_id}, usage for ${key.name}`}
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
            {key.auto_rotate ? 'Auto-rotates' : 'Rotation due'}
            {formatDate(key.rotation_due_at)}
          </small>{/if}
        {#if key.rotated_secret_claim_expires_at && !key.revoked_at}<br /><StatusBadge
            label="Rotated secret ready"
            tone="accent"
          /><br /><small>
            Claim until {formatDate(key.rotated_secret_claim_expires_at)}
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
        {:else if budget !== 'unlimited'}
          {#each periods as period (period)}
            {@const window = key.budget[period]}
            {@const limit = currentBudgetLimit(window)}
            {#if window && limit !== null}
              {@const duration = window.budget_duration === undefined ? key.budget_duration : window.budget_duration}
              {@const label = period === 'total' ? (duration ? `Total (${duration})` : 'Lifetime') : stateTitle(period)}
              {@const adjustment = rolloverText(window.rollover_adjustment)}
              <small>{label} {formatBudget(window.accrued)} / {formatBudget(limit)}</small>
              {#if adjustment}<small>{adjustment}</small>{/if}
            {/if}
          {/each}
          {#if key.budget.enforcement_state}
            <BudgetStatus report={key.budget} configuredMode={key.enforcement_mode} />
          {:else if budget === 'exhausted' || budget === 'unknown' || budget === 'reached'}
            <StatusBadge label={budgetStateLabel(budget)} tone={budget === 'exhausted' ? 'danger' : 'warning'} />
          {/if}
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
            <span class="sr-only">{key.name}</span>
          </a>
          <Menu label={`Actions for ${key.name}`}>
            <a href={resolve(`usage?api_key_id=${key.id}`)}>Usage <span class="sr-only">for {key.name}</span></a>
            {#if rowEditable && usable}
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
                {#if key.rotated_secret_claim_expires_at && onClaimRotatedSecret}
                  <button type="button" onclick={() => onClaimRotatedSecret(key)} disabled={busy}>
                    {busyKey === `claim-${key.id}` ? 'Claiming…' : 'Claim rotated secret'}
                  </button>
                {/if}
                <button type="button" onclick={() => onRotate(key)} disabled={busy}>
                  {busyKey === `rotate-${key.id}` ? 'Rotating…' : 'Rotate'}
                </button>
              {/if}
            {/if}
            {#if rowEditable && !key.revoked_at}
              <hr />
              <button type="button" class="danger" onclick={() => onRevoke(key)} disabled={busy}>
                {busyKey === `revoke-${key.id}` ? 'Revoking…' : 'Revoke'}
              </button>
            {/if}
          </Menu>
        </div>
      </td>
    {/snippet}
  </QueryTable>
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
