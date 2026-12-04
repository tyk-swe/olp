<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import FormField from '#lib/components/FormField.svelte';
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

  const keys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: access.allows('GET /api/v1/api-keys')
  }));
  const projectKeysList = $derived(
    (keys.data ?? []).filter(
      (key) =>
        key.project_id === projectId && (!key.revoked_at || key.id === keyId)
    )
  );

  function validate() {
    return validateBudget({
      projectId,
      routeId,
      keyId,
      daily,
      monthly,
      enabled
    });
  }

  function persist(input: CodeBudgetWrite, requestId: string) {
    return saveCodeBudget(
      current
        ? { kind: 'update', body: input, current }
        : { kind: 'create', body: input, requestId }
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
      Optional hard UTC token caps. All matching enabled budgets apply together,
      and scope cannot change after creation.
    </p>
    <FormField label="Route scope" error={undefined} full>
      {#snippet control(attributes)}
        <select {...attributes} bind:value={routeId} disabled={!!current}>
          <option value="">All project routes</option>
          {#each routes as route (route.id)}
            <option value={route.id}>/code/{route.slug}</option>
          {/each}
          {#if routeId && !routes.some((r) => r.id === routeId)}
            <option value={routeId}>{routeId} · current selection</option>
          {/if}
        </select>
      {/snippet}
    </FormField>
    <FormField label="API key scope" error={undefined} full>
      {#snippet control(attributes)}
        <select {...attributes} bind:value={keyId} disabled={!!current}>
          <option value="">All project keys</option>
          {#each projectKeysList as key (key.id)}
            <option value={key.id}>{key.name}</option>
          {/each}
          {#if keyId && !projectKeysList.some((key) => key.id === keyId)}
            <option value={keyId}>{keyId} · current selection</option>
          {/if}
        </select>
      {/snippet}
    </FormField>
    <FormField
      label="Daily hard token limit (UTC)"
      error={fieldErrors.daily}
      full
    >
      {#snippet control(attributes)}
        <input
          {...attributes}
          inputmode="numeric"
          bind:value={daily}
          placeholder="No daily cap"
        />
      {/snippet}
    </FormField>
    <FormField
      label="Monthly hard token limit (UTC)"
      error={fieldErrors.monthly}
      full
    >
      {#snippet control(attributes)}
        <input
          {...attributes}
          inputmode="numeric"
          bind:value={monthly}
          placeholder="No monthly cap"
        />
      {/snippet}
    </FormField>
    <label class="check-field">
      <input type="checkbox" bind:checked={enabled} />Enabled
    </label>
  {/snippet}
</ResourceEditorForm>
