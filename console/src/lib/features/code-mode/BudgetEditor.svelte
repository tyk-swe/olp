<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    saveCodeBudget,
    type CodeBudget,
    type CodeRoute,
    type CodeBudgetWrite
  } from '#lib/features/code-mode/api.js';
  import { validateBudget, type ResourceEditorProps } from './drafts';
  import ResourceEditorForm from './ResourceEditorForm.svelte';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';

  let {
    current,
    projectId,
    routes,
    allowed,
    onDraftChange,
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
    enabled: access.can('api_keys.read')
  }));
  const projectKeysList = $derived(
    (keys.data ?? []).filter((key) => key.project_id === projectId)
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
  {onSaved}
  {onCancel}
  referenceError={keys.error}
>
  <p class="section-help">
    Budgets are optional. Every enabled matching budget reserves a proven safe
    bound before each generation, without injecting an output limit. Operations
    with no proven bound are refused only when an enabled budget matches.
    Earlier and unknown consumption count, disabling a budget keeps its
    reservations, scope cannot change and all matching budgets apply together.
  </p>
  <div class="form-field">
    <label for="code-budget-route">Route scope</label>
    <select id="code-budget-route" bind:value={routeId} disabled={!!current}>
      <option value="">All project routes</option>
      {#each routes as route (route.id)}<option value={route.id}>
          {route.slug}
        </option>{/each}
      {#if routeId && !routes.some((r) => r.id === routeId)}
        <option value={routeId}>{routeId} · current selection</option>
      {/if}
    </select>
  </div>
  <div class="form-field">
    <label for="code-budget-key">Key scope</label>
    <select id="code-budget-key" bind:value={keyId} disabled={!!current}>
      <option value="">All project keys</option>
      {#each projectKeysList as key (key.id)}<option value={key.id}>
          {key.name}
        </option>{/each}
      {#if keyId && !projectKeysList.some((key) => key.id === keyId)}
        <option value={keyId}>{keyId} · current selection</option>
      {/if}
    </select>
  </div>
  <div class="form-field">
    <label for="code-daily">Daily hard token limit (UTC)</label>
    <input
      id="code-daily"
      inputmode="numeric"
      bind:value={daily}
      placeholder="No daily cap"
    />
  </div>
  <div class="form-field">
    <label for="code-monthly">Monthly hard token limit (UTC)</label>
    <input
      id="code-monthly"
      inputmode="numeric"
      bind:value={monthly}
      placeholder="No monthly cap"
    />
  </div>
  <label class="check-field">
    <input type="checkbox" bind:checked={enabled} />Enabled
  </label>
</ResourceEditorForm>
