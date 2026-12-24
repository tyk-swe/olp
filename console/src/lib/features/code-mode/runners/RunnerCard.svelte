<script lang="ts">
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import ResourceCard from '../ResourceCard.svelte';
  import { codeKeys } from '../api.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import BlockedOrigins from './BlockedOrigins.svelte';
  import RunnerLogsDrawer from './RunnerLogsDrawer.svelte';
  import UpgradeRunnerDialog from './UpgradeRunnerDialog.svelte';
  import { watchRunner, lifecycle, type Lifecycle, revoke, type Runner } from './api.js';
  import PersonalPools from './PersonalPools.svelte';
  import RunnerControls from './RunnerControls.svelte';

  let {
    runner,
    refresh,
    canActivate,
    onActivated,
    busy = $bindable(false)
  }: {
    onActivated?: (id: string) => void;
    busy?: boolean;
    runner: Runner;
    refresh: () => Promise<unknown>;
    canActivate: boolean;
  } = $props();
  const client = useQueryClient();
  const paired = $derived(runner.placement === 'paired');
  const ready = $derived(runner.online && runner.signed_in);

  const access = useRole();
  const container = $derived(runner.execution_mode === 'container' && !paired);
  const canManage = $derived(
    container && !runner.revoked_at && access.allows('POST /api/v1/code/plugin-runners/{id}/lifecycle')
  );
  const action = useMutation();
  let drawer = $state<'logs' | 'upgrade'>();
  let working = $state(false);
  $effect(() => {
    busy = working || action.busy;
  });
  const connecting = $derived(runner.runtime_state === 'starting');
  const streamId = $derived(container && !runner.revoked_at && connecting ? runner.id : '');
  $effect(() => {
    if (streamId) return watchRunner(streamId, refresh);
  });
  const states: Record<Runner['runtime_state'], string> = {
    running: 'Running',
    sleeping: 'Sleeping · wakes on request',
    starting: 'Starting',
    stopped: 'Stopped',
    error: 'Error',
    offline: 'Offline'
  };
  const controls: Record<Lifecycle, string> = { start: 'Start', stop: 'Stop', restart: 'Restart' };
  async function change(operation: Lifecycle) {
    await action.submit(
      operation,
      (value, key) => lifecycle(runner.id, value, key),
      async () => {
        await refresh();
      },
      { key: operation }
    );
  }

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
      {#if paired}<StatusBadge label="Paired · local" />{/if}
      {#if container}
        <StatusBadge
          label={states[runner.runtime_state]}
          tone={runner.runtime_state === 'running'
            ? 'success'
            : runner.runtime_state === 'error'
              ? 'danger'
              : 'warning'}
        />
      {:else}
        <StatusBadge label={runner.online ? 'Online' : 'Offline'} tone={runner.online ? 'success' : 'warning'} />
      {/if}
      <StatusBadge label={runner.egress_mode === 'public_https' ? 'Public HTTPS' : 'Allowlist'} />
      <StatusBadge label={runner.signed_in ? 'Signed in' : 'Signed out'} />
      {#if ready}<StatusBadge label="Ready" tone="success" />{/if}
      {#if !onActivated}<ConfirmAction
          label="Revoke runner"
          description={`Disconnect ${runner.name} permanently and stop active work. This cannot be undone.`}
          identity={runner.id}
          run={(requestId) => revoke(runner.id, requestId)}
          done={revoked}
          danger
          small
        />{/if}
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
    {#if runner.last_error}<Callout tone="danger">{runner.last_error}</Callout>{/if}
    {#if canManage}
      <div class="page-actions">
        {#each Object.entries(controls) as [operation, label] (operation)}
          <Button
            small
            disabled={busy ||
              (operation === 'start' && (runner.runtime_state === 'running' || runner.runtime_state === 'starting')) ||
              (operation === 'stop' && runner.runtime_state === 'stopped')}
            busy={action.key === operation}
            onclick={() => change(operation as Lifecycle)}
          >
            {label}
          </Button>
        {/each}
        <Button small onclick={() => (drawer = 'logs')}>Logs & Egress</Button>
        {#if !onActivated}<Button small disabled={busy} busy={false} onclick={() => (drawer = 'upgrade')}>
            Upgrade
          </Button>{/if}
      </div>
      <FormErrorSummary message={action.error} />
      {#if drawer === 'logs'}<RunnerLogsDrawer {runner} onClose={() => (drawer = undefined)} />
      {:else if drawer === 'upgrade'}<UpgradeRunnerDialog
          {runner}
          {refresh}
          onClose={() => (drawer = undefined)}
        />{/if}
    {/if}
    {#if runner.blocked_origins.length}<BlockedOrigins {runner} events={runner.blocked_origins} />{/if}
    {#if paired && !runner.signed_in}
      <p>Stop the runner if it’s running, then sign in on the paired machine.</p>
      <CommandSnippet ariaLabel="Copy login command" value="olp-runner login --account DIR" />
    {/if}
    {#if !container && (!runner.online || (paired && !runner.signed_in))}
      <p>Use the account directory and your OLP server URL. Leave the process running and refresh status.</p>
      <CommandSnippet ariaLabel="Copy serve command" value="olp-runner serve --account DIR --server URL" />
    {:else if runner.online || (container && runner.runtime_state === 'sleeping')}
      {#key runner.signed_in}
        <RunnerControls {runner} {refresh} {canActivate} {onActivated} bind:busy={working} />
      {/key}
    {/if}
    {#if runner.profile_id && !onActivated}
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
