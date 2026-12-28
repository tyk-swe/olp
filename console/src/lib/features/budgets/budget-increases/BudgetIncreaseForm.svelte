<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { EntitySource } from '#lib/components/entityOptions.js';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { routeSlugOptions } from '#lib/domain/options.js';
  import { projectKeys } from '#lib/domain/projects/api.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { IncreaseInput } from './api';
  import { budgetWindowLabels, type IncreaseDraft, type IncreaseField } from './increaseDraft';
  import {
    getProjectAttributionBudgets,
    getProjectAttributionPolicy,
    listEndUserDigests,
    toAttributionLabelOptions,
    toAttributionValueOptions,
    toEndUserDigestOptions,
    type EndUserScopeKind
  } from './targetPickers';

  let {
    draft = $bindable(),
    errors,
    busy,
    submitted,
    canOrganize,
    canInstall,
    targetPicker,
    onSubmit,
    onReset,
    onCancel
  }: {
    draft: IncreaseDraft;
    errors: FieldErrors<IncreaseField>;
    busy: boolean;
    submitted: IncreaseInput | null;
    canOrganize: boolean;
    canInstall: boolean;
    targetPicker: { source: EntitySource; label: string } | null;
    onSubmit: (event: SubmitEvent & { currentTarget: HTMLFormElement }) => void;
    onReset: () => void;
    onCancel: () => void;
  } = $props();

  const access = useRole();
  const canReadUsage = $derived(access.allows('GET /api/v1/usage/breakdown'));
  const canReadAttributionBudgets = $derived(access.allows('GET /api/v1/projects/{project_id}/attribution-budgets'));
  const canReadAttributionPolicy = $derived(access.allows('GET /api/v1/projects/{project_id}/attribution-policy'));

  const boundaryGroups = $derived([
    {
      label: 'Core scopes',
      options: [
        { value: 'api_key' as const, label: 'API key' },
        { value: 'budget_group' as const, label: 'Budget group' },
        { value: 'project' as const, label: 'Project' },
        ...(canOrganize ? [{ value: 'organization' as const, label: 'Organization' }] : []),
        ...(canInstall ? [{ value: 'installation' as const, label: 'Installation' }] : [])
      ]
    },
    {
      label: 'Fine-grained scopes',
      options: [
        { value: 'key_route' as const, label: 'API key and route' },
        { value: 'key_end_user' as const, label: 'API key and end user' },
        { value: 'project_end_user' as const, label: 'Project and end user' },
        { value: 'attribution' as const, label: 'Project attribution' }
      ]
    }
  ]);

  const needsDigest = $derived(draft.kind === 'key_end_user' || draft.kind === 'project_end_user');
  const isAttribution = $derived(draft.kind === 'attribution');
  const scopedResourceId = $derived(draft.resourceId.trim());

  const endUserQuery = createQuery(() => ({
    queryKey: ['budget-increases', 'end-users', draft.kind, scopedResourceId] as const,
    queryFn: ({ signal }) => listEndUserDigests(draft.kind as EndUserScopeKind, scopedResourceId, signal),
    enabled: needsDigest && Boolean(scopedResourceId) && canReadUsage,
    notifyOnChangeProps: 'all'
  }));

  const endUserOptions = $derived(toEndUserDigestOptions(endUserQuery.data));

  const endUserSource: EntitySource = () => ({
    get data() {
      return endUserOptions;
    },
    get isError() {
      return endUserQuery.isError;
    },
    get error() {
      return endUserQuery.error;
    },
    get isEnabled() {
      return endUserQuery.isEnabled;
    },
    get isAllowed() {
      return canReadUsage;
    },
    get isPending() {
      return endUserQuery.isPending;
    },
    get isFetching() {
      return endUserQuery.isFetching;
    },
    hasNextPage: false,
    isFetchingNextPage: false,
    serverFiltered: false,
    refetch: () => endUserQuery.refetch()
  });

  const showEndUserPicker = $derived(
    needsDigest &&
      Boolean(scopedResourceId) &&
      canReadUsage &&
      !endUserQuery.isError &&
      (endUserQuery.isPending || endUserOptions.length > 0)
  );

  const endUserManualHint = $derived.by(() => {
    if (!scopedResourceId) {
      return `Choose ${draft.kind === 'key_end_user' ? 'an API key' : 'a project'} to browse recent hashes, or paste a 64-character hex hash.`;
    }
    if (!canReadUsage || endUserQuery.isError) {
      return 'Paste the 64-character hex end-user hash.';
    }
    if (endUserQuery.isSuccess && endUserOptions.length === 0) {
      return 'No recent end-user hashes observed for this scope. Paste a 64-character hex hash.';
    }
    return 'Paste a 64-character hex end-user hash.';
  });

  const attributionBudgetsQuery = createQuery(() => ({
    queryKey: projectKeys.attributionBudgets(scopedResourceId),
    queryFn: ({ signal }) => getProjectAttributionBudgets(scopedResourceId, signal),
    enabled: isAttribution && Boolean(scopedResourceId) && canReadAttributionBudgets,
    notifyOnChangeProps: 'all'
  }));

  const attributionPolicyQuery = createQuery(() => ({
    queryKey: projectKeys.attributionPolicy(scopedResourceId),
    queryFn: ({ signal }) => getProjectAttributionPolicy(scopedResourceId, signal),
    enabled: isAttribution && Boolean(scopedResourceId) && canReadAttributionPolicy,
    notifyOnChangeProps: 'all'
  }));

  const attributionLabelOptions = $derived(
    toAttributionLabelOptions(attributionBudgetsQuery.data, attributionPolicyQuery.data)
  );

  const attributionValueOptions = $derived(
    toAttributionValueOptions(draft.label, draft.window, attributionBudgetsQuery.data, attributionPolicyQuery.data)
  );

  const attributionPending = $derived(
    (canReadAttributionBudgets && attributionBudgetsQuery.isPending) ||
      (canReadAttributionPolicy && attributionPolicyQuery.isPending)
  );

  const canBrowseAttribution = $derived(
    isAttribution && Boolean(scopedResourceId) && (canReadAttributionBudgets || canReadAttributionPolicy)
  );

  const attributionLabelSource: EntitySource = () => ({
    get data() {
      return attributionLabelOptions;
    },
    isError: false,
    error: null,
    get isEnabled() {
      return canBrowseAttribution;
    },
    get isAllowed() {
      return canReadAttributionBudgets || canReadAttributionPolicy;
    },
    get isPending() {
      return attributionPending && attributionLabelOptions.length === 0;
    },
    get isFetching() {
      return attributionBudgetsQuery.isFetching || attributionPolicyQuery.isFetching;
    },
    hasNextPage: false,
    isFetchingNextPage: false,
    serverFiltered: false,
    refetch: async () => undefined
  });

  const attributionValueSource: EntitySource = () => ({
    get data() {
      return attributionValueOptions;
    },
    isError: false,
    error: null,
    get isEnabled() {
      return canBrowseAttribution && Boolean(draft.label.trim());
    },
    get isAllowed() {
      return canReadAttributionBudgets || canReadAttributionPolicy;
    },
    get isPending() {
      return attributionPending && attributionValueOptions.length === 0;
    },
    get isFetching() {
      return attributionBudgetsQuery.isFetching || attributionPolicyQuery.isFetching;
    },
    hasNextPage: false,
    isFetchingNextPage: false,
    serverFiltered: false,
    refetch: async () => undefined
  });

  const showAttributionLabelPicker = $derived(
    canBrowseAttribution && (attributionPending || attributionLabelOptions.length > 0)
  );
  const showAttributionValuePicker = $derived(
    canBrowseAttribution && Boolean(draft.label.trim()) && (attributionPending || attributionValueOptions.length > 0)
  );
</script>

<form novalidate class="stack" onsubmit={onSubmit}>
  <FormRequiredLegend />
  <fieldset disabled={busy || submitted !== null}>
    <div class="form-grid">
      <SelectField label="Budget boundary" error={errors.kind} groups={boundaryGroups} bind:value={draft.kind} />
      {#if targetPicker}
        <FormField label={targetPicker.label} error={errors.resourceId} required>
          {#snippet control(attributes)}
            {#key targetPicker.source}
              <EntityPicker
                {...attributes}
                source={targetPicker.source}
                bind:value={draft.resourceId}
                emptyLabel="Choose one"
              />
            {/key}
          {/snippet}
        </FormField>
      {/if}
      {#if draft.kind === 'key_route'}
        <FormField label="Route slug" error={errors.route} required>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={routeSlugOptions}
              bind:value={draft.route}
              emptyLabel="Choose a route"
            />
          {/snippet}
        </FormField>
      {/if}
      {#if needsDigest}
        {#if showEndUserPicker}
          <FormField
            label={FIELDS.endUserHash.label}
            error={errors.digest}
            hint="Select a recent end-user hash from usage, or switch to manual hash paste."
            required
          >
            {#snippet control(attributes)}
              {#key `${draft.kind}:${scopedResourceId}`}
                <EntityPicker
                  {...attributes}
                  source={endUserSource}
                  bind:value={draft.digest}
                  allowCustom
                  emptyLabel="Filter recent end-user hashes…"
                  manualLabel="Paste a 64-character hash manually"
                  manualPlaceholder="64-character hex hash"
                />
              {/key}
            {/snippet}
          </FormField>
        {:else}
          <InputField
            label={FIELDS.endUserHash.label}
            error={errors.digest}
            hint={endUserManualHint}
            class="mono"
            placeholder="64-character hex hash"
            required
            bind:value={draft.digest}
          />
        {/if}
      {/if}
      {#if isAttribution}
        {#if showAttributionLabelPicker}
          <FormField label="Attribution label" error={errors.label} required>
            {#snippet control(attributes)}
              {#key scopedResourceId}
                <EntityPicker
                  {...attributes}
                  source={attributionLabelSource}
                  bind:value={draft.label}
                  allowCustom
                  emptyLabel="Choose or enter an attribution label"
                  manualLabel="Type a custom label"
                  manualPlaceholder="Attribution label"
                />
              {/key}
            {/snippet}
          </FormField>
        {:else}
          <InputField label="Attribution label" error={errors.label} required bind:value={draft.label} />
        {/if}
        {#if showAttributionValuePicker}
          <FormField label="Attribution value" error={errors.value} required>
            {#snippet control(attributes)}
              {#key `${scopedResourceId}:${draft.label.trim()}`}
                <EntityPicker
                  {...attributes}
                  source={attributionValueSource}
                  bind:value={draft.value}
                  allowCustom
                  emptyLabel="Choose or enter an attribution value"
                  manualLabel="Type a custom value"
                  manualPlaceholder="Attribution value"
                />
              {/key}
            {/snippet}
          </FormField>
        {:else}
          <InputField label="Attribution value" error={errors.value} required bind:value={draft.value} />
        {/if}
      {/if}
      <SelectField label="Budget window" error={errors.window} options={budgetWindowLabels} bind:value={draft.window} />
      <InputField label="Additional USD" error={errors.amount} bind:value={draft.amount} inputmode="decimal" required />
      <DateTimeField
        label="Earlier expiry (optional)"
        error={errors.expires}
        hint="Blank = window end."
        bind:value={draft.expires}
      />
      <InputField label="Reason" error={errors.reason} bind:value={draft.reason} required />
    </div>
  </fieldset>
  <div class="form-actions">
    <Button disabled={busy} onclick={onCancel}>Cancel</Button>
    {#if submitted}<Button disabled={busy} busy={false} onclick={onReset}>Start another request</Button>{/if}
    <Button variant="primary" {busy} type="submit">
      {submitted ? 'Retry increase' : 'Create increase'}
    </Button>
  </div>
</form>

<style>
  .form-actions {
    justify-content: flex-end;
  }
</style>
