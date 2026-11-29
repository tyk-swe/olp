<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    saveCodePool,
    type CodeAccount,
    type CodePool,
    type CodePoolWrite
  } from '#lib/features/code-mode/api.js';

  import { adapterLabel, poolKindLabels } from './presentation';
  import { validatePool, type ResourceEditorProps } from './drafts';
  import ResourceEditorForm from './ResourceEditorForm.svelte';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';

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
  const projectKeysList = $derived(
    (keys.data ?? []).filter((key) => key.project_id === projectId)
  );
  const eligibleKeys = $derived(
    projectKeysList.filter(
      (key) => kind === 'shared' || key.created_by === owner
    )
  );
  const selectedUnavailableKeys = $derived(
    keyIds.filter((id) => !eligibleKeys.some((key) => key.id === id))
  );
  const selectedUnavailableAccounts = $derived(
    accountIds.filter((id) => !accounts.some((account) => account.id === id))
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
  <div class="form-field">
    <label for="code-name">Name</label>
    <input id="code-name" bind:value={name} required maxlength="100" />
  </div>
  <div class="form-field">
    <label for="code-kind">Pool kind</label>
    <select id="code-kind" bind:value={kind} disabled={!!current}>
      {#each Object.entries(poolKindLabels) as [value, label] (value)}
        <option {value}>{label}</option>
      {/each}
    </select>
  </div>
  {#if kind === 'personal'}
    <div class="form-field">
      <label for="code-owner">Owner</label>
      <select id="code-owner" bind:value={owner} required disabled={!!current}>
        <option value="">Choose a project member</option>
        {#each members.data ?? [] as member (member.user_id)}<option
            value={member.user_id}
          >
            {member.email}
          </option>{/each}
        {#if owner && !members.data?.some((m) => m.user_id === owner)}<option
            value={owner}
          >
            {owner}
          </option>{/if}
      </select>
      <small>
        Personal pools accept only keys issued by their owner. Pool kind and
        owner cannot change.
      </small>
    </div>
  {:else}<p class="section-help">
      Shared pools serve only the explicitly assigned project keys below.
    </p>{/if}
  <fieldset>
    <legend>Assigned accounts</legend>
    {#each accounts as account (account.id)}<label class="check-field">
        <input
          type="checkbox"
          bind:group={accountIds}
          value={account.id}
        />{account.name} · {adapterLabel(account.adapter)} · {account.eligible
          ? 'eligible'
          : 'ineligible'}
      </label>
      {#if accountIds.includes(account.id)}
        <div class="form-field">
          <label for={`code-weight-${account.id}`}>
            Weight for {account.name}
          </label>
          <input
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
            required
          />
        </div>
      {/if}
    {/each}
    {#each selectedUnavailableAccounts as id (id)}<label class="check-field">
        <input type="checkbox" bind:group={accountIds} value={id} />{id} · unavailable
        selection
      </label>{/each}
    {#if !accounts.length}<p class="section-help">
        No accounts in this project yet.
      </p>{/if}
  </fieldset>
  <fieldset>
    <legend>Explicit API-key permissions</legend>
    {#each eligibleKeys as key (key.id)}
      <label class="check-field">
        <input type="checkbox" bind:group={keyIds} value={key.id} />
        {key.name} · {key.created_by_email}{key.revoked_at ? ' · revoked' : ''}
      </label>
    {/each}
    {#each selectedUnavailableKeys as id (id)}
      <label class="check-field">
        <input type="checkbox" bind:group={keyIds} value={id} />
        {id} · unavailable or not owned by this owner; remove before saving
      </label>
    {/each}
    {#if !eligibleKeys.length}
      <p class="section-help">
        No matching keys available.
        <a href={resolve('keys')}>Manage OLP keys</a>.
      </p>
    {/if}
  </fieldset>
</ResourceEditorForm>
