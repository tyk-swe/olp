<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import ConnectQuickstart from './ConnectQuickstart.svelte';
  import { selectConnectionExample, type ConnectionPolicy } from './connectionExample';

  let { policy }: { policy: ConnectionPolicy } = $props();

  const canConnect = $derived(!policy.paused_at && policy.scopes?.includes('inference') === true);
  const routes = createQuery(() => ({ ...routeQueries.all(), enabled: canConnect }));
  const groupLookup = $derived(!!policy.project_id && !!policy.allowed_route_groups?.length);
  const groups = createQuery(() => ({
    ...projectQueries.routeGroups(policy.project_id ?? ''),
    enabled: canConnect && groupLookup
  }));
  const catalog = createQuery(() => ({ ...routeQueries.catalog(), enabled: canConnect }));
  const example = $derived(
    canConnect ? selectConnectionExample(policy, routes.data ?? [], groups.data?.groups, catalog.data) : undefined
  );
  const loadingExample = $derived(
    canConnect && (routes.isPending || (groupLookup && groups.isPending) || catalog.isPending)
  );
</script>

{#if policy.paused_at}
  <p class="muted">Resume this key before sending gateway requests.</p>
{:else if !policy.scopes?.includes('inference')}
  <p class="muted">This key needs the inference scope to send gateway requests.</p>
{:else if loadingExample}
  <Skeleton label="Finding an SDK example…" rows={3} />
{:else if example}
  <p class="section-help">
    Export your saved secret as <code>OLP_API_KEY</code> and send requests to route <code>{example.route}</code>.
  </p>
  <ConnectQuickstart route={example.route} sdks={example.sdks} />
{:else}
  <p class="muted">No compatible route is available for a connection test with this key.</p>
{/if}

<style>
  p {
    margin: 0;
  }
</style>
