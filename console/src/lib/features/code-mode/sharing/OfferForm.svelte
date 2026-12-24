<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { runnerSummary } from '../presentation.js';
  import { runnerQuery, isOwnedPairedRunner } from '../runners/api.js';
  import type { CodePool, CodeAccount } from '../api.js';
  import { useCodeModeContext } from '../codeModeState.svelte.js';
  import { disclosure, emptyOffer, offerShare, sharesQuery, validateOffer, type Offer, type Share } from './api.js';

  let { accounts, pools, shares }: { accounts: CodeAccount[]; pools: CodePool[]; shares: Share[] } = $props();
  const errorId = $props.id();
  const ctx = useCodeModeContext();
  const client = useQueryClient();
  const access = useRole();
  const runners = createQuery(() => ({
    ...runnerQuery(ctx.projectId, access.user?.id ?? ''),
    enabled: Boolean(ctx.projectId && access.user?.id)
  }));
  const paired = $derived(
    (runners.data ?? []).filter((runner) => isOwnedPairedRunner(runner, ctx.projectId, access.user?.id))
  );
  const activated = $derived(
    accounts.filter(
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
          { queryKey: sharesQuery(ctx.principal, ctx.projectId).queryKey },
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

<QueryView query={runners} loading="Loading paired runners…">
  {#if !activated.length}
    <EmptyState title="Activate a paired account to offer it">
      Sign in and activate at least one paired runner account before offering it to a shared pool.
    </EmptyState>
  {:else if !pools.length}
    <EmptyState title="This project has no shared pools">
      Create a shared account pool in this project before offering paired accounts.
    </EmptyState>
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
          <fieldset class="scroll-choices">
            <legend>Models to share</legend>
            {#each selected.models as model (model)}
              <label class="check-field">
                <input
                  type="checkbox"
                  value={model}
                  bind:group={draft.models}
                  aria-invalid={action.fieldErrors.models ? 'true' : undefined}
                  aria-describedby={action.fieldErrors.models ? errorId : undefined}
                />{model}
              </label>
            {/each}
          </fieldset>
          <FieldError id={errorId} message={action.fieldErrors.models} />
          <Callout tone="warning">{disclosure}</Callout>
        {/if}
      </fieldset>
      <FormErrorSummary message={action.error} />
      <FormActions submit="Offer account" busy={action.busy} disabled={!selected || !available.length} />
    </form>
  {/if}
</QueryView>
