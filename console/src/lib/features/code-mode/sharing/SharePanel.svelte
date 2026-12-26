<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { stateTitle } from '#lib/format.js';
  import { holds } from '#lib/session/authorization.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { codeKeys } from '../api.js';
  import { useCodeModeContext } from '../codeModeState.svelte.js';
  import { codeQueries } from '../queries.svelte.js';
  import { decideShare, disclosure, sharesQuery, type Decision, type Share } from './api.js';
  import OfferForm from './OfferForm.svelte';
  import ResourceCard from '../ResourceCard.svelte';

  const ctx = useCodeModeContext();
  const access = useRole();
  const capture = usePrincipalLifetime(() => {});
  const client = useQueryClient();
  const action = useMutation();
  const shares = createQuery(() => sharesQuery(ctx.principal, ctx.projectId));
  const canOffer = $derived(holds(access.user, 'keys'));
  const accounts = createQuery(() => ({ ...codeQueries.allAccounts(ctx.projectId), enabled: canOffer }));
  const pools = createQuery(() => codeQueries.allPools(ctx.projectId));
  const sharing = $derived(shares.isPending || shares.isError ? shares : pools);
  const active = $derived(
    (shares.data ?? []).filter((share) => share.project_id === ctx.projectId && !share.revoked_at)
  );
  const shared = $derived(
    (pools.data ?? []).filter((pool) => pool.project_id === ctx.projectId && pool.kind === 'shared')
  );
  const canApprove = $derived(ctx.allowed && holds(access.user, 'configure'));

  function poolName(id: string) {
    return shared.find((pool) => pool.id === id)?.name ?? id;
  }

  async function decide(share: Share, kind: Decision['kind']) {
    const approve = kind === 'approve';
    const target = `${share.account_name} in ${ctx.projectName} / ${poolName(share.pool_id)}`;
    const current = capture();
    const confirmed = await confirmAction({
      title: `${approve ? 'Approve' : 'Withdraw'} ${target}?`,
      body: approve
        ? `${disclosure} Approval attaches this ${share.billing} account for ${share.models.join(', ')}.`
        : 'This cancels the offer or removes the account from this pool and stops its active work there.',
      confirmLabel: approve ? 'Approve share' : 'Withdraw share',
      danger: !approve
    });
    if (!confirmed || !current()) return;
    await action.submit(
      { id: share.id, kind },
      decideShare,
      async () => {
        notify(approve ? 'Account attached. Republish existing routes to use it.' : 'Share withdrawn.');
        await client.invalidateQueries({ queryKey: codeKeys.root }, { throwOnError: true });
      },
      { key: `${kind}:${share.id}`, acceptPrefix: 'Share updated, but refreshing failed.' }
    );
  }
</script>

<div class="stack">
  <div class="page-actions">
    <h3>Sharing in {ctx.projectName}</h3>
    <Button small busy={shares.isFetching} disabled={action.busy} onclick={() => shares.refetch()}>
      Refresh shares
    </Button>
  </div>
  <QueryView query={sharing} loading="Loading account shares and pools…">
    {#if canOffer}
      <QueryView query={accounts} loading="Loading activated accounts…">
        <OfferForm accounts={accounts.data ?? []} pools={shared} shares={active} />
      </QueryView>
    {/if}
    <FormErrorSummary message={action.error} />
    {#each active as share (share.id)}
      <ResourceCard title={`${share.account_name} / ${poolName(share.pool_id)}`}>
        <p>{share.provider} · Paired · {stateTitle(share.billing)} · Build <code>{share.build_digest}</code></p>
        <p>Shared models are {share.models.join(', ')}.</p>
        {#if share.billing === 'metered'}
          <p>Select this runner on a priced paid target for each shared model you want to use.</p>
        {/if}
        {#if share.approved_at}
          <p>Approved and attached. Republish existing routes to use this account.</p>
        {:else}
          <p>Awaiting project approval. Approval attaches the account to this pool automatically.</p>
          {#if canApprove}
            <Callout tone="warning">{disclosure}</Callout>
          {/if}
        {/if}
        {#snippet actions()}
          {#if canApprove && !share.approved_at}
            <Button
              variant="primary"
              disabled={action.busy}
              busy={action.key === `approve:${share.id}`}
              srContext={`for ${share.account_name}`}
              onclick={() => decide(share, 'approve')}
            >
              Approve share
            </Button>
          {/if}
          {#if canApprove || share.offered_by === access.user?.id}
            <Button
              disabled={action.busy}
              busy={action.key === `revoke:${share.id}`}
              srContext={`for ${share.account_name}`}
              onclick={() => decide(share, 'revoke')}
            >
              Withdraw share
            </Button>
          {/if}
        {/snippet}
      </ResourceCard>
    {:else}
      <EmptyState title="No pending or approved shares">
        Paired account offers awaiting approval or attached to shared pools will appear here.
      </EmptyState>
    {/each}
  </QueryView>
</div>
