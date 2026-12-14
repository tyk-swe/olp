<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { runnerSummary } from '../presentation.js';
  import { runnerQuery } from '../runners/runnerKeys.js';
  import type { CodePool } from '../api.js';
  import { useCodeModeContext } from '../codeModeState.svelte.js';
  import { codeQueries } from '../queries.svelte.js';
  import { offerShare, type Offer, type Share } from './api.js';
  import { disclosure, emptyOffer, validateOffer } from './offer.js';
  import { shareKeys } from './shareKeys.js';

  let { pools, shares }: { pools: CodePool[]; shares: Share[] } = $props();
  const ctx = useCodeModeContext();
  const client = useQueryClient();
  const accounts = createQuery(() => codeQueries.allAccounts(ctx.projectId));
  const access = useRole();
  const runners = createQuery(() => runnerQuery(ctx.projectId, access.user?.id ?? ''));
  const paired = $derived(
    (runners.data ?? []).filter(
      (runner) =>
        runner.owner_id === access.user?.id &&
        runner.project_id === ctx.projectId &&
        runner.placement === 'paired' &&
        !runner.revoked_at
    )
  );
  const activated = $derived(
    (accounts.data ?? []).filter(
      (account) =>
        account.project_id === ctx.projectId &&
        account.runner?.placement === 'paired' &&
        paired.some((runner) => runner.id === account.id)
    )
  );
  const action = useMutation<keyof Offer>();
  let draft = $state(emptyOffer());
  const selected = $derived(activated.find((account) => account.id === draft.runner_id));
  const runner = $derived(paired.find((item) => item.id === draft.runner_id));
  const available = $derived(
    pools.filter((pool) => !shares.some((share) => share.runner_id === draft.runner_id && share.pool_id === pool.id))
  );

  async function submit(form: HTMLFormElement) {
    const checked = validateOffer(draft, selected, available);
    if (!action.check(checked)) return focusFormError(form);
    const saved = await action.submit(
      checked.value,
      offerShare,
      async () => {
        draft = emptyOffer();
        notify('Account offered for project approval.');
        await client.invalidateQueries(
          { queryKey: shareKeys.shares(ctx.principal, ctx.projectId) },
          { throwOnError: true }
        );
      },
      {
        serverFields: { runner_id: 'runner_id', pool_id: 'pool_id', models: 'models' },
        acceptPrefix: 'Offer saved, but refreshing failed.'
      }
    );
    if (!saved) await focusFormError(form);
  }
</script>

<QueryView query={accounts} loading="Loading activated accounts…">
  <QueryView query={runners} loading="Loading paired runners…">
    {#if !activated.length}
      <EmptyState title="Activate a paired account to offer it" />
    {:else if !pools.length}
      <EmptyState title="This project has no shared pools" />
    {:else}
      <form
        class="stack"
        novalidate
        onsubmit={(event) => {
          event.preventDefault();
          void submit(event.currentTarget);
        }}
      >
        <fieldset class="stack" disabled={action.busy}>
          <SelectField
            label="Paired account"
            placeholder="Choose an account"
            options={activated.map(({ id, name }) => ({ value: id, label: name }))}
            bind:value={() => draft.runner_id, (runner_id) => (draft = { ...emptyOffer(), runner_id })}
            error={action.fieldErrors.runner_id}
          />
          {#if selected?.runner && runner}
            <p>
              {runnerSummary(selected.runner)} · {runner.package_name}
              {runner.version} · Build <code>{runner.build_digest}</code>
            </p>
            <SelectField
              label="Shared pool"
              placeholder="Choose a pool"
              options={available.map(({ id, name }) => ({ value: id, label: name }))}
              bind:value={draft.pool_id}
              error={action.fieldErrors.pool_id}
            />
            {#if !available.length}<p>All shared pools already have an offer or approval for this account.</p>{/if}
            <fieldset class="stack">
              <legend>Models to share</legend>
              {#each selected.models as model (model)}
                <label class="check-field">
                  <input type="checkbox" value={model} bind:group={draft.models} />{model}
                </label>
              {/each}
              <FormErrorSummary message={action.fieldErrors.models} />
            </fieldset>
            <Callout tone="warning">{disclosure}</Callout>
          {/if}
        </fieldset>
        <FormErrorSummary message={action.error} />
        <FormActions submit="Offer account" busy={action.busy} disabled={!selected || !available.length} />
      </form>
    {/if}
  </QueryView>
</QueryView>
