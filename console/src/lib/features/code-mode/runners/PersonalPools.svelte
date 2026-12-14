<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { codeKeys, type CodePool } from '../api.js';
  import { codeQueries } from '../queries.svelte.js';
  import { setPersonalPool, type Runner } from './api.js';

  let { runner }: { runner: Runner } = $props();
  const access = useRole();
  const capture = usePrincipalLifetime(() => {});
  const client = useQueryClient();
  const action = useMutation();
  const pools = createQuery(() => codeQueries.allPools(runner.project_id));
  const personal = $derived(
    (pools.data ?? []).filter(
      (pool) =>
        pool.project_id === runner.project_id && pool.kind === 'personal' && pool.owner_user_id === access.user?.id
    )
  );

  async function update(pool: CodePool, attached: boolean) {
    if (!attached) {
      const current = capture();
      const confirmed = await confirmAction({
        title: `Detach ${runner.name} from ${pool.name}?`,
        body: 'This removes the account from this pool. The runner stays paired.',
        confirmLabel: 'Detach account',
        danger: true
      });
      if (!confirmed || !current()) return;
    }
    await action.submit(
      { pool_id: pool.id, attached },
      (body, requestId) => setPersonalPool(runner.id, body, requestId),
      async () => {
        notify(attached ? 'Account attached' : 'Account detached');
        await client.invalidateQueries({ queryKey: codeKeys.root }, { throwOnError: true });
      },
      { key: pool.id, acceptPrefix: 'Pool updated, but refreshing failed.' }
    );
  }
</script>

<h4>Your personal pools</h4>
<QueryView query={pools} loading="Loading personal pools…" compact>
  <FormErrorSummary message={action.error} />
  {#if personal.length}
    <p>
      After attaching this account, ask a project manager to
      {runner.billing === 'metered'
        ? 'enable paid API targets, select this runner with a priced provider and slot, then publish the route.'
        : 'publish the route you want to use.'}
    </p>
  {/if}
  {#each personal as pool (pool.id)}
    {@const attached = pool.account_ids.includes(runner.id)}
    <div class="page-actions">
      <Button small disabled={action.busy} busy={action.key === pool.id} onclick={() => update(pool, !attached)}>
        {attached ? `Detach from ${pool.name}` : `Attach to ${pool.name}`}
      </Button>
    </div>
  {:else}
    <p>Ask a project manager to create a personal pool for you and publish the route you want to use.</p>
  {/each}
</QueryView>
