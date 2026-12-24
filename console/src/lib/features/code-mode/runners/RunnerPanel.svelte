<script lang="ts">
  import type { RunnerSelection } from './drafts.js';
  import { untrack, type Snippet } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { holds } from '#lib/session/authorization.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { pluginQueries } from '#lib/domain/plugins/api.js';
  import PairDialog from './PairDialog.svelte';
  import RunnerCard from './RunnerCard.svelte';
  import { runnerQuery } from './api.js';

  let {
    projectId,
    canConfigure,
    actions,
    initialRunner
  }: { initialRunner?: RunnerSelection; actions?: Snippet; projectId: string; canConfigure: boolean } = $props();
  const access = useRole();
  const paired = $derived(holds(access.user, 'keys'));
  const managed = $derived(access.allows('POST /api/v1/code/plugin-runners/managed'));
  const visible = $derived(access.allows('GET /api/v1/code/plugin-runners') && (paired || managed || canConfigure));
  const runtime = createQuery(() => ({ ...pluginQueries.runtime(), enabled: managed }));
  const container = $derived(managed && !!runtime.data?.enabled);
  let expanded = $state<boolean>();
  let pairing = $state(untrack(() => initialRunner));
  const runners = createQuery(() => ({
    ...runnerQuery(projectId, access.user?.id ?? ''),
    enabled: visible && Boolean(projectId),
    refetchInterval: ({ state }) =>
      state.data?.some(
        (runner) => runner.placement === 'managed' && runner.execution_mode === 'container' && !runner.revoked_at
      )
        ? 10000
        : false
  }));
  const owned = $derived(
    (runners.data ?? []).filter((runner) => runner.project_id === projectId && runner.owner_id === access.user?.id)
  );
  const open = $derived(expanded ?? (!!initialRunner || container || owned.length > 0 || runners.isError));
  const refresh = () => runners.refetch();
</script>

{#if visible || actions}
  <div class="page-actions">
    {@render actions?.()}
    {#if visible}
      <Button small aria-expanded={open} onclick={() => (expanded = !open)}>Runner providers</Button>
      {#if paired || container}
        <Button
          variant="primary"
          busy={managed && runtime.isPending}
          onclick={() => {
            expanded = true;
            pairing = { buildId: '', local: false };
          }}
        >
          Add plugin account
        </Button>
      {/if}
      {#if open}<Button small busy={runners.isFetching} onclick={refresh}>Refresh status</Button>{/if}
    {/if}
  </div>
{/if}
{#if visible && managed}<QueryError query={runtime} title="Could not load the plugin runtime" />{/if}
{#if visible && open}
  <section class="stack" aria-label="Runner providers">
    <QueryView keepOnRefreshError query={runners} loading="Loading runners…" errorTitle="Could not load runners">
      {#each owned as runner (runner.id)}
        <RunnerCard {runner} {refresh} canActivate={runner.placement === 'paired' ? paired : canConfigure} />
      {:else}
        <EmptyState title="No runners paired in this project yet.">
          Pair a local runner or launch a managed plugin runner to connect community provider accounts.
          {#snippet action()}
            {#if paired || container}
              <Button
                variant="primary"
                busy={managed && runtime.isPending}
                onclick={() => {
                  pairing = { buildId: '', local: false };
                }}
              >
                Add plugin account
              </Button>
            {/if}
          {/snippet}
        </EmptyState>
      {/each}
    </QueryView>
    {#if pairing !== undefined && (paired || container) && (!managed || !runtime.isPending)}
      <PairDialog
        selection={pairing}
        {projectId}
        {paired}
        managed={container}
        {refresh}
        onClose={() => (pairing = undefined)}
      />
    {/if}
  </section>
{/if}
