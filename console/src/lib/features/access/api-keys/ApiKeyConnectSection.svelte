<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import MCPConnectPanel from '#lib/features/agents/MCPConnectPanel.svelte';
  import ConnectQuickstart from './ConnectQuickstart.svelte';
  import { selectConnectionExample, type ConnectionPolicy } from './connectionExample';

  let { policy }: { policy: ConnectionPolicy } = $props();

  const hasInference = $derived(!policy.paused_at && policy.scopes?.includes('inference') === true);
  const hasTools = $derived(!policy.paused_at && policy.scopes?.includes('tools') === true);
  const routes = createQuery(() => ({ ...routeQueries.all(), enabled: hasInference }));
  const groupLookup = $derived(!!policy.project_id && !!policy.allowed_route_groups?.length);
  const groups = createQuery(() => ({
    ...projectQueries.routeGroups(policy.project_id ?? ''),
    enabled: hasInference && groupLookup
  }));
  const catalog = createQuery(() => ({ ...routeQueries.catalog(), enabled: hasInference }));
  const example = $derived(
    hasInference ? selectConnectionExample(policy, routes.data ?? [], groups.data?.groups, catalog.data) : undefined
  );
  const loadingExample = $derived(
    hasInference && (routes.isPending || (groupLookup && groups.isPending) || catalog.isPending)
  );
</script>

{#if policy.paused_at}
  <p class="muted">Resume this key before sending gateway requests.</p>
{:else if !hasInference && !hasTools}
  <p class="muted">This key needs the inference or tools scope to send gateway requests.</p>
{:else}
  <div class="connect-sections">
    {#if hasInference}
      {#if loadingExample}
        <Skeleton label="Finding an SDK example…" rows={3} />
      {:else if example}
        <div class="connect-block">
          <p class="section-help">
            Export your saved secret as <code>OLP_API_KEY</code> and send requests to route
            <code>{example.route}</code>.
          </p>
          <ConnectQuickstart route={example.route} sdks={example.sdks} />
        </div>
      {:else}
        <p class="muted">No compatible route is available for a connection test with this key.</p>
      {/if}
    {/if}
    {#if hasTools}
      {#if policy.allowed_toolsets?.length}
        <MCPConnectPanel />
      {:else}
        <p class="muted">To connect MCP clients, add a toolset to this key's Allowed published toolsets.</p>
      {/if}
    {/if}
  </div>
{/if}

<style>
  p {
    margin: 0;
  }

  .connect-sections {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
  }

  .connect-block {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.5rem;
  }
</style>
