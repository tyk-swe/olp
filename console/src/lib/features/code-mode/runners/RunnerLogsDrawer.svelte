<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import LiveRefreshControl from '#lib/components/LiveRefreshControl.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import BlockedOrigins from './BlockedOrigins.svelte';
  import { logsQuery, type Runner } from './api.js';

  const LOGS_POLL_INTERVAL = 3_000;

  let { runner, onClose }: { runner: Runner; onClose: () => void } = $props();
  let paused = $state(false);
  let previousRunnerId: string | undefined;

  $effect(() => {
    const currentId = runner.id;
    if (previousRunnerId !== undefined && previousRunnerId !== currentId) {
      paused = false;
    }
    previousRunnerId = currentId;
  });

  const logs = createQuery(() => ({
    ...logsQuery(runner.id),
    refetchInterval: paused ? false : LOGS_POLL_INTERVAL,
    refetchIntervalInBackground: false
  }));

  function handleClose() {
    paused = false;
    onClose();
  }
</script>

<Dialog title="Logs & Egress" placement="side" onClose={handleClose}>
  <div class="stack">
    <h3>{runner.name}</h3>
    <p>
      {runner.egress_mode === 'public_https'
        ? 'Public HTTPS'
        : `Allowlist · ${runner.allowed_origins.join(', ') || 'No origins'}`}
    </p>
    {#key runner.id}
      <LiveRefreshControl
        bind:paused
        intervalMs={LOGS_POLL_INTERVAL}
        refreshing={logs.isFetching}
        lastUpdatedAt={logs.dataUpdatedAt}
        refreshLabel="Refresh logs"
        onRefresh={() => logs.refetch()}
      />
    {/key}
    <QueryView query={logs} loading="Loading logs…" keepOnRefreshError>
      {#if logs.data}
        <BlockedOrigins {runner} events={logs.data.blocked_origins} />
        {#if logs.data.truncated}<p>Showing the most recent output.</p>{/if}
        <h3>Standard output</h3>
        <CodeBlock label="Standard output" maxHeight="24rem">{logs.data.stdout || 'No output'}</CodeBlock>
        <h3>Standard error</h3>
        <CodeBlock label="Standard error" maxHeight="24rem">{logs.data.stderr || 'No errors'}</CodeBlock>
      {/if}
    </QueryView>
  </div>
</Dialog>
