<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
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

  const access = useRole();
  const canViewRoutes = $derived(access.allows('GET /api/v1/routes'));
  const canViewProviders = $derived(access.allows('GET /api/v1/providers'));
  const canCreateKey = $derived(access.allows('POST /api/v1/api-keys'));
  const canTestPlayground = $derived(access.allows('POST /api/v1/playground'));
  const hasHandoffActions = $derived(canViewRoutes || canViewProviders || canCreateKey || canTestPlayground);
  const stagedProviders = $derived(
    plan.actions.filter((item) => item.kind === 'provider' && item.action !== 'noop' && item.action !== 'delete').length
  );
  const stagedRoutes = $derived(
    plan.actions.filter((item) => item.kind === 'route' && item.action !== 'noop' && item.action !== 'delete').length
  );
  const applySummary = $derived.by(() => {
    const providerText = `${stagedProviders} ${stagedProviders === 1 ? 'provider' : 'providers'} configured`;
    const routeText = `${stagedRoutes} ${stagedRoutes === 1 ? 'route' : 'routes'} saved as unpublished drafts`;
    if (stagedProviders > 0 && stagedRoutes > 0) {
      return hasCode
        ? `${providerText} and ${routeText}. Published coding routes are live; review and publish your route drafts to start serving traffic.`
        : `${providerText} and ${routeText}. Review and publish your route drafts to start serving traffic.`;
    }
    if (stagedRoutes > 0) {
      return hasCode
        ? `${routeText}. Published coding routes are live; review and publish your route drafts to start serving traffic.`
        : `${routeText}. Review and publish your route drafts to start serving traffic.`;
    }
    if (stagedProviders > 0) {
      return hasCode
        ? `${providerText}. Published coding routes are live.`
        : `${providerText}. Staged routes remain unpublished drafts until reviewed and published.`;
    }
    return hasCode
      ? 'Configuration applied. Published coding routes are live.'
      : 'Configuration staged. Staged routes remain unpublished drafts until reviewed and published.';
  });
</script>

{#snippet handoffActions()}
  {#if canViewRoutes}
    <a class="button button-primary button-sm" href={resolve('routes')}>Review route drafts</a>
  {/if}
  {#if canViewProviders}
    <a class="button button-secondary button-sm" href={resolve('providers')}>View providers</a>
  {/if}
  {#if canCreateKey}
    <a class="button button-secondary button-sm" href={resolve('keys/new')}>Create API key</a>
  {/if}
  {#if canTestPlayground}
    <a class="button button-secondary button-sm" href={resolve('playground')}>Open Playground</a>
  {/if}
{/snippet}

{#snippet unavailablePlugin(item: ConfigurationPlanItem)}
  {@const approval = item.detail === 'plugin_not_approved'}
  Plugin build <span class="mono">{item.key}</span> (pinned by {pinnedBy(item.key)}) {approval
    ? 'awaits approval'
    : 'is not installed here'}: {approval ? 'an owner approves it' : 'install and approve it'} on the
  <a href={resolve('plugins')}>Plugins page</a>, then plan again.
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
      Exports never carry grants. After applying, enroll a grant for each of these credential slots. Their providers
      activate only once the slots they serve with hold one.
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
          {#if item.kind === 'plugin'}{@render unavailablePlugin(item)}{:else}{itemLabel(item)}{/if}
        </li>{/each}
    </ul>
  {/if}
  {#each requiredSecrets as ref (ref)}
    <div class="form-field">
      <label for={`secret-${ref}`}>
        Credential <span class="mono">{ref}</span>
      </label>
      <input id={`secret-${ref}`} type="password" autocomplete="off" bind:value={secrets[ref]} />
    </div>
  {/each}
  {#if plan.blockers.length === 0 && plan.conflicts.length === 0}
    <div class="form-actions">
      <Button variant="primary" onclick={apply} busy={applying} disabled={busy && !applying}>
        {applying ? 'Applying…' : 'Apply'}
      </Button>
    </div>
  {/if}
  {#if applyResult === 'staged'}
    <div data-testid="apply-handoff">
      <Callout
        tone="success"
        title={hasCode ? 'Configuration applied' : 'Configuration staged'}
        actions={hasHandoffActions ? handoffActions : undefined}
      >
        <p data-testid="apply-result">{applySummary}</p>
      </Callout>
    </div>
  {/if}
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
