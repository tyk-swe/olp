<script lang="ts">
  import { untrack } from 'svelte';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { ownedPairedQuery } from './runners/api.js';
  import { hasPairedRunnerAccount } from './inventory';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { saveCodePool, type CodeAccount, type CodePool, type CodePoolWrite } from '#lib/features/code-mode/api.js';
  import { validatePool, type ResourceEditorProps } from './drafts';
  import { accountStatusBadge, adapterLabel, pairedRunnerWarning, poolKindLabels, runnerSummary } from './presentation';
  import ResourceEditorForm from './ResourceEditorForm.svelte';

  let {
    current,
    projectId,
    accounts,
    allowed,
    onDraftChange,
    onBusyChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodePool> & { accounts: CodeAccount[] } = $props();

  const access = useRole();
  const initial = untrack(() => current);
  let name = $state(initial?.name ?? '');
  let kind = $state<CodePool['kind']>(initial?.kind ?? 'personal');
  let owner = $state(initial?.owner_user_id ?? untrack(() => access.user?.id) ?? '');
  let selectedIds = $state([...(initial?.account_ids ?? [])]);
  let accountWeights = $state<Record<string, number>>(initial?.account_weights ?? {});
  let keyIds = $state([...(initial?.api_key_ids ?? [])]);

  const keys = createQuery(() => ({ ...apiKeyQueries.all(), enabled: access.allows('GET /api/v1/api-keys') }));
  const members = createQuery(() => ({
    ...projectQueries.allMembers(projectId),
    enabled: access.allows('GET /api/v1/projects/{project_id}/members')
  }));

  const paired = $derived(accounts.some((account) => account.runner?.placement === 'paired'));
  const owned = createQuery(() => ownedPairedQuery(projectId, access.user?.id ?? '', !current && paired));
  const eligibleAccounts = $derived(
    accounts.filter(
      (account) =>
        account.runner?.placement !== 'paired' ||
        (current
          ? current.account_ids.includes(account.id)
          : kind === 'personal' && owner === access.user?.id && owned.data?.has(account.id))
    )
  );
  const accountIds = $derived(
    selectedIds.filter(
      (id) => initial?.account_ids.includes(id) || eligibleAccounts.some((account) => account.id === id)
    )
  );

  const eligibleKeys = $derived(
    (keys.data ?? []).filter(
      (key) =>
        key.project_id === projectId &&
        (kind === 'shared' || key.created_by === owner) &&
        (!key.revoked_at || keyIds.includes(key.id))
    )
  );
  const selectedUnavailableKeys = $derived(keyIds.filter((id) => !eligibleKeys.some((key) => key.id === id)));
  const selectedUnavailableAccounts = $derived(
    accountIds.filter((id) => !accounts.some((account) => account.id === id))
  );
  const hasCustomWeights = $derived(accountIds.some((id) => (accountWeights[id] ?? 1) !== 1));

  function validate() {
    return validatePool({ projectId, name, kind, owner, accountIds, accountWeights, keyIds });
  }

  function persist(input: CodePoolWrite, requestId: string) {
    return saveCodePool(
      current ? { kind: 'update', body: input, current } : { kind: 'create', body: input, requestId }
    );
  }
</script>

<ResourceEditorForm
  title="pool"
  creating={!current}
  {allowed}
  {validate}
  {persist}
  {onDraftChange}
  {onBusyChange}
  {onSaved}
  {onCancel}
  referenceError={keys.error || members.error}
>
  {#snippet children({ fieldErrors })}
    <InputField
      label="Pool name"
      error={fieldErrors.name}
      full
      bind:value={name}
      maxlength={100}
      placeholder="e.g. Engineering Subscriptions"
    />

    <SelectField
      label="Pool access"
      hint={kind === 'personal'
        ? 'Personal pools only accept API keys issued by their owner. Pool access cannot change after creation.'
        : 'Shared pools serve any explicitly authorized project API key below.'}
      full
      bind:value={kind}
      disabled={!!current}
      options={poolKindLabels}
    />

    {#if kind === 'personal'}
      <SelectField
        label="Owner"
        error={fieldErrors.owner}
        full
        bind:value={owner}
        disabled={!!current}
        placeholder="Choose a project member"
        options={(members.data ?? []).map((member) => ({ value: member.user_id, label: member.email }))}
      >
        {#if owner && !members.data?.some((m) => m.user_id === owner)}
          <option value={owner}>{owner}</option>
        {/if}
      </SelectField>
    {/if}

    <fieldset>
      <legend>Assigned accounts</legend>
      {#if fieldErrors.accountIds}
        <p class="field-error">{fieldErrors.accountIds}</p>
      {/if}
      {#each eligibleAccounts as account (account.id)}
        {@const status = accountStatusBadge(account)}
        <label class="check-field account-option">
          <input type="checkbox" bind:group={selectedIds} value={account.id} />
          <span class="option-name">
            {account.name}
            {#if account.runner}<small>{runnerSummary(account.runner)}</small>{/if}
          </span>
          <span class="badge">{adapterLabel(account.adapter)}</span>
          <StatusBadge label={status.label} tone={status.tone} />
        </label>
      {/each}
      {#each selectedUnavailableAccounts as id (id)}
        <label class="check-field">
          <input type="checkbox" bind:group={selectedIds} value={id} />
          {id} · unavailable
        </label>
      {/each}
      {#if paired}
        <p class="section-help">
          You can add your paired accounts to a new personal pool. For a shared pool, offer the account under Sharing.
          It joins automatically after both approvals.
        </p>
        {#if owned.error && !current}<p class="field-error">Could not load your paired accounts.</p>{/if}
      {/if}
      {#if !accounts.length}
        <p class="section-help">No accounts in this project yet. Add one under Accounts first.</p>
      {/if}
    </fieldset>

    {#if hasPairedRunnerAccount(accountIds, accounts)}
      <Callout tone="warning">{pairedRunnerWarning}</Callout>
    {/if}

    {#if accountIds.length > 1 || hasCustomWeights}
      <Advanced label="Traffic weights (equal by default)" open={hasCustomWeights}>
        {#each accountIds as id (id)}
          {@const account = accounts.find((item) => item.id === id)}
          {#if account}
            <FormField label={`Weight for ${account.name}`} error={fieldErrors[`weight:${id}`]} full>
              {#snippet control(attributes)}
                <input
                  {...attributes}
                  type="number"
                  min="1"
                  max="2147483647"
                  step="1"
                  value={accountWeights[account.id] ?? 1}
                  oninput={(event) => {
                    accountWeights = { ...accountWeights, [account.id]: event.currentTarget.valueAsNumber };
                  }}
                />
              {/snippet}
            </FormField>
          {/if}
        {/each}
      </Advanced>
    {/if}

    <fieldset>
      <legend>Authorized API keys</legend>
      {#if fieldErrors.keyIds}
        <p class="field-error">{fieldErrors.keyIds}</p>
      {/if}
      {#each eligibleKeys as key (key.id)}
        <label class="check-field account-option">
          <input type="checkbox" bind:group={keyIds} value={key.id} />
          <span class="option-name">{key.name}</span>
          <small class="muted">{key.created_by_email}</small>
          {#if key.revoked_at}
            <StatusBadge label="Revoked" tone="danger" />
          {/if}
        </label>
      {/each}
      {#each selectedUnavailableKeys as id (id)}
        <label class="check-field">
          <input type="checkbox" bind:group={keyIds} value={id} />
          {id} · unavailable or owned by another user; uncheck before saving
        </label>
      {/each}
      {#if !eligibleKeys.length}
        <p class="section-help">
          No matching active keys available.
          <a href={resolve('keys/new')}>Create an OLP API key</a>.
        </p>
      {/if}
    </fieldset>
  {/snippet}
</ResourceEditorForm>

<style>
  .account-option {
    flex-wrap: wrap;
    gap: 0.4rem;
  }

  .option-name {
    font-weight: 500;
  }

  .muted {
    font-size: var(--text-caption);
  }
</style>
