<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Button from '#lib/components/Button.svelte';
  import BlockedOrigins from './BlockedOrigins.svelte';
  import { logsQuery, type Runner } from './api.js';
  let { runner, onClose }: { runner: Runner; onClose: () => void } = $props();
  const logs = createQuery(() => ({ ...logsQuery(runner.id), refetchInterval: 3000 }));
</script>

<Dialog title="Logs & Egress" placement="side" {onClose}>
  <div class="stack">
    <h3>{runner.name}</h3>
    <p>
      {runner.egress_mode === 'public_https'
        ? 'Public HTTPS'
        : `Allowlist · ${runner.allowed_origins.join(', ') || 'No origins'}`}
    </p>
    <Button class="self-start" busy={logs.isFetching} onclick={() => logs.refetch()}>Refresh logs</Button>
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
