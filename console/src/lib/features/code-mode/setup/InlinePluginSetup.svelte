<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import Button from '#lib/components/Button.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ManagedLaunch from '../runners/ManagedLaunch.svelte';
  import RunnerCard from '../runners/RunnerCard.svelte';
  import { runnerQuery } from '../runners/api.js';

  let {
    projectId,
    busy = $bindable(false),
    onActivated
  }: { projectId: string; busy: boolean; onActivated: (id: string) => void } = $props();
  const access = useRole();
  let runnerId = $state('');
  const runners = createQuery(() => ({ ...runnerQuery(projectId, access.user?.id ?? ''), enabled: !!runnerId }));
  const runner = $derived(
    runners.data?.find(
      (item) => item.id === runnerId && item.project_id === projectId && item.owner_id === access.user?.id
    )
  );
  const refresh = () => runners.refetch();
</script>

<section class="stack">
  <h3>Magpie plugin account</h3>
  {#if runnerId}
    <QueryView query={runners} loading="Loading runner…" keepOnRefreshError>
      {#if runner}
        <RunnerCard {runner} {refresh} canActivate {onActivated} bind:busy />
      {:else}
        <p role="status">Waiting for the new runner.</p>
        <Button onclick={refresh}>Refresh status</Button>
      {/if}
    </QueryView>
  {:else}
    <ManagedLaunch
      {projectId}
      bind:busy
      onLaunch={(id) => {
        busy = false;
        runnerId = id;
      }}
    />
  {/if}
</section>
