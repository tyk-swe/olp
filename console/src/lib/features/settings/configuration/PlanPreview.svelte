<script lang="ts">
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import type { ConfigurationPlan, ConfigurationPlanItem } from './api.js';

  let {
    plan,
    actions,
    enrollments,
    requiredSecrets,
    secrets = $bindable(),
    busy,
    applying,
    applyResult,
    hasCode,
    apply,
    itemLabel,
    pinnedBy
  }: {
    plan: ConfigurationPlan;
    actions: ConfigurationPlanItem[];
    enrollments: string[];
    requiredSecrets: string[];
    secrets: Record<string, string>;
    busy: boolean;
    applying: boolean;
    applyResult: string;
    hasCode: boolean;
    apply: () => void;
    itemLabel: (item: ConfigurationPlanItem) => string;
    pinnedBy: (digest: string) => string;
  } = $props();
</script>

{#snippet unavailablePlugin(item: ConfigurationPlanItem)}
  Plugin build <span class="mono">{item.key}</span> (pinned by {pinnedBy(
    item.key
  )})
  {#if item.detail === 'plugin_unconfined_disabled'}
    is unconfined, and this deployment does not enable unconfined plugins: an
    operator enables that tier, then plan again.
  {:else}
    {@const approval = item.detail === 'plugin_not_approved'}
    {approval ? 'awaits approval' : 'is not installed here'}: {approval
      ? 'an owner approves it'
      : 'install and approve it'} on the
    <a href={resolve('plugins')}>Plugins page</a>
    , then plan again.
  {/if}
{/snippet}

<div class="card stack-card plan" data-testid="promotion-plan">
  <small class="mono muted">Digest {plan.digest}</small>
  {#if actions.length}
    <h3>Actions</h3>
    <ul data-testid="plan-actions">
      {#each actions as item (item.kind + item.key + item.action)}<li>
          {itemLabel(item)}
        </li>{/each}
    </ul>
  {/if}
  {#if enrollments.length}
    <h3>Grant enrollment</h3>
    <p>
      Exports never carry grants. After applying, enroll a grant for each of
      these credential slots. Their providers activate only once the slots they
      serve with hold one.
    </p>
    <ul data-testid="plan-grant-enrollments">
      {#each enrollments as ref (ref)}<li class="mono">{ref}</li>{/each}
    </ul>
  {/if}
  {#if plan.conflicts.length}
    <h3>Conflicts</h3>
    <ul data-testid="plan-conflicts" class="problems">
      {#each plan.conflicts as item (item.kind + item.key)}<li>
          {itemLabel(item)}
        </li>{/each}
    </ul>
  {/if}
  {#if plan.blockers.length}
    <h3>Blockers</h3>
    <ul data-testid="plan-blockers" class="problems">
      {#each plan.blockers as item (item.kind + item.key)}<li>
          {#if item.kind === 'plugin'}{@render unavailablePlugin(
              item
            )}{:else}{itemLabel(item)}{/if}
        </li>{/each}
    </ul>
  {/if}
  {#each requiredSecrets as ref (ref)}
    <div class="form-field">
      <label for={`secret-${ref}`}>
        Credential <span class="mono">{ref}</span>
      </label>
      <input
        id={`secret-${ref}`}
        type="password"
        autocomplete="off"
        bind:value={secrets[ref]}
      />
    </div>
  {/each}
  {#if plan.blockers.length === 0 && plan.conflicts.length === 0}
    <div class="form-actions">
      <button
        class="button button-primary"
        type="button"
        onclick={apply}
        disabled={busy}
        aria-busy={applying}
      >
        {applying ? 'Applying…' : 'Apply'}
      </button>
    </div>
  {/if}
  {#if applyResult === 'staged'}<Callout tone="success">
      <p data-testid="apply-result">
        {hasCode ? 'Configuration applied.' : 'Configuration staged.'}
      </p>
    </Callout>{/if}
</div>

<style>
  ul {
    display: grid;
    gap: 0.25rem;
    margin: 0;
    padding-left: 1.25rem;
    overflow-wrap: anywhere;
  }

  .problems {
    color: var(--danger);
  }
</style>
