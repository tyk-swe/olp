<script lang="ts">
  import { untrack } from 'svelte';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    saveCodePool,
    type CodeAccount,
    type CodePool,
    type CodePoolWrite
  } from '#lib/features/code-mode/api.js';
  import { validatePool, type ResourceEditorProps } from './drafts';
  import {
    accountStatusBadge,
    adapterLabel,
    poolKindLabels
  } from './presentation';
  import ResourceEditorForm from './ResourceEditorForm.svelte';

  let {
    current,
    projectId,
    accounts,
    allowed,
    onDraftChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodePool> & { accounts: CodeAccount[] } = $props();

  const access = useRole();
  const initial = untrack(() => current);
  let name = $state(initial?.name ?? '');
  let kind = $state<CodePool['kind']>(initial?.kind ?? 'personal');
  let owner = $state(
    initial?.owner_user_id ?? untrack(() => access.user?.id) ?? ''
  );
  let accountIds = $state([...(initial?.account_ids ?? [])]);
  let accountWeights = $state<Record<string, number>>(
    initial?.account_weights ?? {}
  );
  let keyIds = $state([...(initial?.api_key_ids ?? [])]);

  const keys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: access.can('api_keys.read')
  }));
  const members = createQuery(() => ({
    ...projectQueries.allMembers(projectId),
    enabled: access.allows('GET /api/v1/projects/{project_id}/members')
  }));

  const eligibleKeys = $derived(
    (keys.data ?? []).filter(
      (key) =>
        key.project_id === projectId &&
        (kind === 'shared' || key.created_by === owner) &&
        (!key.revoked_at || keyIds.includes(key.id))
    )
  );
  const selectedUnavailableKeys = $derived(
    keyIds.filter((id) => !eligibleKeys.some((key) => key.id === id))
  );
  const selectedUnavailableAccounts = $derived(
    accountIds.filter((id) => !accounts.some((account) => account.id === id))
  );
  const hasCustomWeights = $derived(
    accountIds.some((id) => (accountWeights[id] ?? 1) !== 1)
  );

  function validate() {
    return validatePool({
      projectId,
      name,
      kind,
      owner,
      accountIds,
      accountWeights,
      keyIds
    });
  }

  function persist(input: CodePoolWrite, requestId: string) {
    return saveCodePool(
      current
        ? { kind: 'update', body: input, current }
        : { kind: 'create', body: input, requestId }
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
  {onSaved}
  {onCancel}
  referenceError={keys.error || members.error}
>
  {#snippet children({ fieldErrors })}
    <FormField label="Pool name" error={fieldErrors.name} full>
      {#snippet control(attributes)}
        <input
          {...attributes}
          id="code-name"
          bind:value={name}
          maxlength="100"
          placeholder="e.g. Engineering Subscriptions"
        />
      {/snippet}
    </FormField>

    <FormField
      label="Pool access"
      error={undefined}
      hint={kind === 'personal'
        ? 'Personal pools only accept API keys issued by their owner. Pool access cannot change after creation.'
        : 'Shared pools serve any explicitly authorized project API key below.'}
      full
    >
      {#snippet control(attributes)}
        <select
          {...attributes}
          id="code-kind"
          bind:value={kind}
          disabled={!!current}
        >
          {#each Object.entries(poolKindLabels) as [value, label] (value)}
            <option {value}>{label}</option>
          {/each}
        </select>
      {/snippet}
    </FormField>

    {#if kind === 'personal'}
      <FormField label="Owner" error={fieldErrors.owner} full>
        {#snippet control(attributes)}
          <select
            {...attributes}
            id="code-owner"
            bind:value={owner}
            disabled={!!current}
          >
            <option value="">Choose a project member</option>
            {#each members.data ?? [] as member (member.user_id)}
              <option value={member.user_id}>{member.email}</option>
            {/each}
            {#if owner && !members.data?.some((m) => m.user_id === owner)}
              <option value={owner}>{owner}</option>
            {/if}
          </select>
        {/snippet}
      </FormField>
    {/if}

    <fieldset>
      <legend>Assigned accounts</legend>
      {#if fieldErrors.accountIds}
        <p class="field-error">{fieldErrors.accountIds}</p>
      {/if}
      {#each accounts as account (account.id)}
        {@const status = accountStatusBadge(account)}
        <label class="check-field account-option">
          <input type="checkbox" bind:group={accountIds} value={account.id} />
          <span class="option-name">{account.name}</span>
          <span class="badge">{adapterLabel(account.adapter)}</span>
          <StatusBadge label={status.label} tone={status.tone} />
        </label>
      {/each}
      {#each selectedUnavailableAccounts as id (id)}
        <label class="check-field">
          <input type="checkbox" bind:group={accountIds} value={id} />
          {id} · unavailable
        </label>
      {/each}
      {#if !accounts.length}
        <p class="section-help">
          No subscription accounts in this project yet. Add one under Accounts
          first.
        </p>
      {/if}
    </fieldset>

    {#if accountIds.length > 1 || hasCustomWeights}
      <Advanced
        label="Traffic weights (equal by default)"
        open={hasCustomWeights}
      >
        {#each accountIds as id (id)}
          {@const account = accounts.find((item) => item.id === id)}
          {#if account}
            <FormField
              label={`Weight for ${account.name}`}
              error={undefined}
              full
            >
              {#snippet control(attributes)}
                <input
                  {...attributes}
                  id={`code-weight-${account.id}`}
                  type="number"
                  min="1"
                  max="2147483647"
                  step="1"
                  value={accountWeights[account.id] ?? 1}
                  oninput={(event) => {
                    accountWeights = {
                      ...accountWeights,
                      [account.id]: event.currentTarget.valueAsNumber
                    };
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
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
