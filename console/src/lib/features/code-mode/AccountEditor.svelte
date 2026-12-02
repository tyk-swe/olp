<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { getProvider } from '#lib/domain/providers/api.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import {
    saveCodeAccount,
    type CodeAccount,
    type CodeAccountWrite
  } from '#lib/features/code-mode/api.js';
  import AccountEnrollment from './AccountEnrollment.svelte';
  import { validateAccount, type ResourceEditorProps } from './drafts';
  import { siblingAdapterModels, subscriptionProfileMeta } from './inventory';
  import ModelTagInput from './ModelTagInput.svelte';
  import {
    extraUsageAdapterFor,
    providerProfilePending,
    showsExtraUsage
  } from './presentation';
  import ResourceEditorForm from './ResourceEditorForm.svelte';
  import SubscriptionProviderPicker from './SubscriptionProviderPicker.svelte';

  let {
    current,
    projectId,
    accounts = [],
    allowed,
    onDraftChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodeAccount> & {
    accounts?: CodeAccount[];
  } = $props();

  const initial = untrack(() => current);
  let name = $state(initial?.name ?? '');
  let providerId = $state(initial?.provider_id ?? '');
  let credentialId = $state(initial?.credential_id ?? '');
  let models = $state<string[]>([...(initial?.models ?? [])]);
  let cycleAnchor = $state(initial?.cycle_anchor ?? '');
  let maxConcurrency = $state<number | undefined>(
    initial?.max_concurrency ?? undefined
  );
  let enabled = $state(initial?.enabled ?? true);
  let extraUsage = $state(
    initial?.extra_usage_enabled == null
      ? ''
      : String(initial.extra_usage_enabled)
  );
  let enrolling = $state(false);

  const credentials = createQuery(() => ({
    ...providerQueries.credentials(providerId),
    enabled: !!providerId
  }));
  const provider = createQuery(() => ({
    queryKey: providerKeys.detail(providerId),
    queryFn: ({ signal }) => getProvider(providerId, signal),
    enabled: !!providerId
  }));

  const enrolledGrants = $derived(
    (credentials.data ?? []).filter((item) => item.grant)
  );
  $effect(() => {
    if (!initial && providerId && !credentialId) {
      const active = enrolledGrants.find((item) => !item.revoked_at);
      if (active) credentialId = active.id;
    }
  });

  const profileId = $derived(provider.data?.configuration.profile_id);
  const profileMeta = $derived(subscriptionProfileMeta(profileId));
  const resolvedAdapter = $derived(initial?.adapter ?? profileMeta?.adapter);
  const modelSuggestions = $derived(
    siblingAdapterModels(accounts, resolvedAdapter, initial?.id)
  );
  const profilePending = $derived(
    providerProfilePending(!initial, providerId, provider.data !== undefined)
  );
  const extraUsageAdapter = $derived(
    extraUsageAdapterFor(initial?.adapter, !initial, profileId)
  );
  const qwenTokenPlan = $derived(
    initial?.adapter === 'qwen_token_plan' ||
      profileId === 'qwen-token-plan' ||
      profileId === 'qwen-token-plan-cn'
  );
  const hasAdvancedValues = $derived(
    maxConcurrency != null ||
      !!cycleAnchor ||
      (showsExtraUsage(extraUsageAdapter) && extraUsage !== '')
  );

  function validate() {
    return validateAccount({
      projectId,
      name,
      providerId,
      credentialId,
      models,
      qwenTokenPlan,
      cycleAnchor,
      maxConcurrency,
      enabled,
      extraUsageAdapter,
      extraUsage,
      recordedExtraUsage: initial?.extra_usage_enabled
    });
  }

  function persist(input: CodeAccountWrite, requestId: string) {
    return saveCodeAccount(
      current
        ? { kind: 'update', body: input, current }
        : { kind: 'create', body: input, requestId }
    );
  }
</script>

<ResourceEditorForm
  title="account"
  creating={!current}
  {allowed}
  {validate}
  {persist}
  {onDraftChange}
  {onSaved}
  {onCancel}
  referenceError={credentials.error || provider.error}
  {enrolling}
  saveBlocked={profilePending}
>
  {#snippet children({ fieldErrors, locked, markDirty })}
    <SubscriptionProviderPicker
      {projectId}
      bind:providerId
      disabled={!!current || enrolling || locked}
      error={fieldErrors.providerId}
      onSelected={({ suggestedName }) => {
        credentialId = '';
        if (!current && !name.trim() && suggestedName) name = suggestedName;
        markDirty();
      }}
    />

    {#if providerId}
      {#if enrolledGrants.length > 0 || credentialId}
        <FormField
          label="Enrolled credential"
          error={fieldErrors.credentialId}
          hint="Replacing a credential must keep the same upstream account principal."
          full
        >
          {#snippet control(attributes)}
            <select
              {...attributes}
              id="code-credential"
              bind:value={credentialId}
              disabled={enrolling}
            >
              <option value="">Choose an enrolled grant</option>
              {#each enrolledGrants as credential (credential.id)}
                <option value={credential.id}>
                  Version {credential.version} · {credential.grant?.principal}
                  {credential.revoked_at ? ' · revoked' : ''}
                </option>
              {/each}
              {#if credentialId && !enrolledGrants.some((c) => c.id === credentialId)}
                <option value={credentialId}>
                  {credentialId} · current selection
                </option>
              {/if}
            </select>
          {/snippet}
        </FormField>
      {:else if fieldErrors.credentialId}
        <p class="field-error" role="alert">{fieldErrors.credentialId}</p>
      {/if}

      {#key providerId}
        <AccountEnrollment
          {providerId}
          allowed={allowed && !locked}
          compact={!!credentialId}
          onComplete={(id) => {
            credentialId = id;
            markDirty();
          }}
          onBusyChange={(value) => (enrolling = value)}
        />
      {/key}
    {/if}

    <FormField label="Account name" error={fieldErrors.name} full>
      {#snippet control(attributes)}
        <input
          {...attributes}
          id="code-name"
          bind:value={name}
          maxlength="100"
          placeholder="e.g. Team Codex Pro"
        />
      {/snippet}
    </FormField>

    <ModelTagInput
      label="Native models"
      bind:models
      suggestions={modelSuggestions}
      suggestionLabel="Used by similar accounts in this project"
      hint={profileMeta?.modelHint ??
        'Exact model IDs forwarded to the subscription. Press Enter or comma to add.'}
      error={fieldErrors.models}
      onchange={markDirty}
    />

    <label class="check-field">
      <input type="checkbox" bind:checked={enabled} />Enabled
    </label>

    <Advanced label="Limits & plan options" open={hasAdvancedValues}>
      <FormField
        label="Maximum simultaneous generations"
        hint="Optional concurrency cap shared across all routes and keys."
        error={fieldErrors.maxConcurrency}
        full
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            id="code-max-concurrency"
            type="number"
            min="1"
            max="2147483647"
            step="1"
            bind:value={maxConcurrency}
            placeholder="No limit"
          />
        {/snippet}
      </FormField>
      {#if qwenTokenPlan}
        <FormField
          label="Subscription cycle anchor"
          hint="Optional. Monthly quota reset is reported on the monthly anniversary of this date."
          error={undefined}
          full
        >
          {#snippet control(attributes)}
            <input
              {...attributes}
              id="code-cycle-anchor"
              type="date"
              bind:value={cycleAnchor}
            />
          {/snippet}
        </FormField>
      {/if}
      {#if showsExtraUsage(extraUsageAdapter)}
        <FormField
          label="Extra Usage (Kimi)"
          hint="Record whether paid fallback beyond plan quota is enabled on this Kimi account."
          error={undefined}
          full
        >
          {#snippet control(attributes)}
            <select
              {...attributes}
              id="code-extra-usage"
              bind:value={extraUsage}
            >
              <option value="">Not recorded</option>
              <option value="true">On</option>
              <option value="false">Off</option>
            </select>
          {/snippet}
        </FormField>
      {/if}
    </Advanced>
  {/snippet}
</ResourceEditorForm>
