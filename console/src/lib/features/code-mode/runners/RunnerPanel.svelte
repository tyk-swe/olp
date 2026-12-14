<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { holds } from '#lib/session/authorization.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import PairDialog from './PairDialog.svelte';
  import RunnerCard from './RunnerCard.svelte';
  import { runnerQuery } from './api.js';

  let { projectId, canConfigure }: { projectId: string; canConfigure: boolean } = $props();
  const access = useRole();
  const paired = $derived(holds(access.user, 'keys'));
  const managed = $derived(access.allows('POST /api/v1/code/plugin-builds'));
  const visible = $derived(access.allows('GET /api/v1/code/plugin-runners') && (paired || managed || canConfigure));
  let open = $state(false);
  let pairing = $state(false);
  const runners = createQuery(() => ({
    ...runnerQuery(projectId, access.user?.id ?? ''),
    enabled: visible && open && Boolean(projectId)
  }));
  const owned = $derived(
    (runners.data ?? []).filter((runner) => runner.project_id === projectId && runner.owner_id === access.user?.id)
  );
  const refresh = () => runners.refetch();
</script>

{#if visible}
  <section class="stack">
    <div class="page-actions">
      <Button aria-expanded={open} onclick={() => (open = !open)}>Runner providers</Button>
      {#if open}
        <Button small busy={runners.isFetching} onclick={refresh}>Refresh status</Button>
        {#if paired || managed}
          <Button variant="primary" small onclick={() => (pairing = true)}>Pair runner</Button>
        {/if}
      {:else}
        <small>{managed ? 'Connect a local or managed provider.' : 'Connect a provider from your own machine.'}</small>
      {/if}
    </div>
    {#if open}
      <QueryView query={runners} loading="Loading runners…" errorTitle="Could not load runners">
        {#each owned as runner (runner.id)}
          <RunnerCard {runner} {refresh} canActivate={runner.placement === 'paired' ? paired : canConfigure} />
        {:else}
          <EmptyState title="No runners paired in this project yet." />
        {/each}
      </QueryView>
      {#if pairing && (paired || managed)}
        <PairDialog {projectId} {paired} {managed} {refresh} onClose={() => (pairing = false)} />
      {/if}
    {/if}
  </section>
{/if}
