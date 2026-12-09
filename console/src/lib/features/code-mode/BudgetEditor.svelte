<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import CheckField from '#lib/components/CheckField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    saveCodeBudget,
    type CodeBudget,
    type CodeBudgetWrite,
    type CodeRoute
  } from '#lib/features/code-mode/api.js';
  import { validateBudget, type ResourceEditorProps } from './drafts';
  import ResourceEditorForm from './ResourceEditorForm.svelte';

  let {
    current,
    projectId,
    routes,
    allowed,
    onDraftChange,
    onBusyChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodeBudget> & { routes: CodeRoute[] } = $props();

  const access = useRole();
  const initial = untrack(() => current);
  let routeId = $state(initial?.route_id ?? '');
  let keyId = $state(initial?.api_key_id ?? '');
  let daily = $state(initial?.daily_tokens?.toString() ?? '');
  let monthly = $state(initial?.monthly_tokens?.toString() ?? '');
  let enabled = $state(initial?.enabled ?? true);

  const keys = createQuery(() => ({ ...apiKeyQueries.all(), enabled: access.allows('GET /api/v1/api-keys') }));
  const projectKeysList = $derived(
    (keys.data ?? []).filter((key) => key.project_id === projectId && (!key.revoked_at || key.id === keyId))
  );

  function validate() {
    return validateBudget({ projectId, routeId, keyId, daily, monthly, enabled });
  }

  function persist(input: CodeBudgetWrite, requestId: string) {
    return saveCodeBudget(
      current ? { kind: 'update', body: input, current } : { kind: 'create', body: input, requestId }
    );
  }
</script>

<ResourceEditorForm
  title="token budget"
  creating={!current}
  {allowed}
  {validate}
  {persist}
  {onDraftChange}
  {onBusyChange}
  {onSaved}
  {onCancel}
  referenceError={keys.error}
>
  {#snippet children({ fieldErrors })}
    <p class="section-help">
      Optional hard UTC token caps. All matching enabled budgets apply together, and scope cannot change after creation.
    </p>
    <SelectField
      label="Route scope"
      full
      bind:value={routeId}
      disabled={!!current}
      placeholder="All project routes"
      options={routes.map((route) => ({ value: route.id, label: `/code/${route.slug}` }))}
    >
      {#if routeId && !routes.some((r) => r.id === routeId)}
        <option value={routeId}>{routeId} · current selection</option>
      {/if}
    </SelectField>
    <SelectField
      label="API key scope"
      full
      bind:value={keyId}
      disabled={!!current}
      placeholder="All project keys"
      options={projectKeysList.map((key) => ({ value: key.id, label: key.name }))}
    >
      {#if keyId && !projectKeysList.some((key) => key.id === keyId)}
        <option value={keyId}>{keyId} · current selection</option>
      {/if}
    </SelectField>
    <InputField
      label="Daily hard token limit (UTC)"
      error={fieldErrors.daily}
      full
      inputmode="numeric"
      bind:value={daily}
      placeholder="No daily cap"
    />
    <InputField
      label="Monthly hard token limit (UTC)"
      error={fieldErrors.monthly}
      full
      inputmode="numeric"
      bind:value={monthly}
      placeholder="No monthly cap"
    />
    <CheckField label="Enabled" bind:checked={enabled} />
  {/snippet}
</ResourceEditorForm>
