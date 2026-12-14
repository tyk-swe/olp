<script lang="ts">
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import ResourceCard from '../ResourceCard.svelte';
  import { codeKeys } from '../api.js';
  import { revoke, type Runner } from './api.js';
  import PersonalPools from './PersonalPools.svelte';
  import RunnerControls from './RunnerControls.svelte';

  let { runner, refresh, canActivate }: { runner: Runner; refresh: () => Promise<unknown>; canActivate: boolean } =
    $props();
  const client = useQueryClient();
  const paired = $derived(runner.placement === 'paired');
  const ready = $derived(runner.online && runner.signed_in);

  async function revoked() {
    notify('Runner revoked');
    await client.invalidateQueries({ queryKey: codeKeys.root });
  }
</script>

<ResourceCard title={runner.name}>
  {#snippet actions()}
    {#if runner.revoked_at}
      <StatusBadge label="Revoked" />
    {:else}
      <StatusBadge label={runner.online ? 'Online' : 'Offline'} tone={runner.online ? 'success' : 'warning'} />
      <StatusBadge label={runner.signed_in ? 'Signed in' : 'Signed out'} />
      {#if ready}<StatusBadge label="Ready" tone="success" />{/if}
      <ConfirmAction
        label="Revoke runner"
        description={`Disconnect ${runner.name} permanently and stop active work. This cannot be undone.`}
        identity={runner.id}
        run={(requestId) => revoke(runner.id, requestId)}
        done={revoked}
        danger
        small
      />
    {/if}
  {/snippet}
  <dl class="detail-list">
    <dt>Provider</dt>
    <dd>{runner.provider} · {stateTitle(runner.placement)}</dd>
    {#if runner.billing}
      <dt>Billing</dt>
      <dd>{stateTitle(runner.billing)}</dd>
    {/if}
    <dt>Package</dt>
    <dd>{runner.package_name}{runner.version ? `@${runner.version}` : ''}</dd>
    <dt>Build</dt>
    <dd><code>{runner.build_digest}</code></dd>
    <dt>Discovery</dt>
    <dd>
      {runner.discovered_at ? formatDate(runner.discovered_at) : 'Pending'}{#if runner.status}
        · {runner.status.models.length} models{/if}
    </dd>
  </dl>
  {#if !runner.revoked_at}
    {#if paired && !runner.signed_in}
      <p>Stop the runner if it’s running, then sign in on the paired machine.</p>
      <CommandSnippet ariaLabel="Copy login command" value="olp-runner login --account DIR" />
    {/if}
    {#if !runner.online || (paired && !runner.signed_in)}
      <p>Use the account directory and your OLP server URL. Leave the process running and refresh status.</p>
      <CommandSnippet ariaLabel="Copy serve command" value="olp-runner serve --account DIR --server URL" />
    {:else}
      {#key runner.signed_in}
        <RunnerControls {runner} {refresh} {canActivate} />
      {/key}
    {/if}
    {#if runner.profile_id}
      {#if paired}
        <p>Account activated. To offer it to a shared pool, use Sharing under Accounts.</p>
        {#if canActivate}
          <PersonalPools {runner} />
        {/if}
      {:else}
        <p>
          Account activated. Add it to a pool.
          {runner.billing === 'metered'
            ? 'Enable paid API targets, select this runner with a priced provider and slot, then publish the route.'
            : 'Publish a route for the covered models.'}
        </p>
      {/if}
    {/if}
  {/if}
</ResourceCard>
