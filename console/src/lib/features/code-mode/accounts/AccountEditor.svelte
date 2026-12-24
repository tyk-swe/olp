<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { providerQueries } from '#lib/domain/providers/api.js';
  import { saveCodeAccount, type CodeAccount, type CodeAccountWrite } from '#lib/features/code-mode/api.js';
  import AccountEnrollment from './AccountEnrollment.svelte';
  import { validateAccount, type ResourceEditorProps } from '#lib/features/code-mode/drafts.js';
  import { suggestedAdapterModels, subscriptionProfileMeta } from '#lib/features/code-mode/inventory.js';
  import ModelTagInput from '#lib/features/code-mode/ModelTagInput.svelte';
  import { extraUsageAdapterFor, providerProfilePending } from '#lib/features/code-mode/presentation.js';
  import { showsExtraUsage } from '#lib/features/code-mode/drafts.js';
  import ResourceEditorForm from '#lib/features/code-mode/ResourceEditorForm.svelte';
  import SubscriptionProviderPicker from './SubscriptionProviderPicker.svelte';

  const id = $props.id();
  let {
    current,
    projectId,
    accounts = [],
    allowed,
    onDraftChange,
    onBusyChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodeAccount> & { accounts?: CodeAccount[] } = $props();

  const initial = untrack(() => current);
  let name = $state(initial?.name ?? '');
  let providerId = $state(initial?.provider_id ?? '');
  let credentialId = $state(initial?.credential_id ?? '');
  let models = $state<string[]>([...(initial?.models ?? [])]);
  let cycleAnchor = $state(initial?.cycle_anchor ?? '');
  let maxConcurrency = $state<number | undefined>(initial?.max_concurrency ?? undefined);
  let enabled = $state(initial?.enabled ?? true);
  let extraUsage = $state(initial?.extra_usage_enabled == null ? '' : String(initial.extra_usage_enabled));
  let enrolling = $state(false);

  const credentials = createQuery(() => ({ ...providerQueries.credentials(providerId), enabled: !!providerId }));
  const provider = createQuery(() => ({ ...providerQueries.detail(providerId), enabled: !!providerId }));

  const enrolledGrants = $derived((credentials.data ?? []).filter((item) => item.grant));
  $effect(() => {
    if (!initial && providerId && !credentialId) {
      const active = enrolledGrants.find((item) => !item.revoked_at);
      if (active) credentialId = active.id;
    }
  });

  const profileId = $derived(provider.data?.configuration.profile_id);
  const profileMeta = $derived(subscriptionProfileMeta(profileId));
  const resolvedAdapter = $derived(initial?.adapter ?? profileMeta?.adapter);
  const modelSuggestions = $derived(suggestedAdapterModels(accounts, resolvedAdapter, initial?.id));
  const profilePending = $derived(providerProfilePending(!initial, providerId, provider.data !== undefined));
  const extraUsageAdapter = $derived(extraUsageAdapterFor(initial?.adapter, !initial, profileId));
  const qwenTokenPlan = $derived(
    initial?.adapter === 'qwen_token_plan' || profileId === 'qwen-token-plan' || profileId === 'qwen-token-plan-cn'
  );
  const hasAdvancedValues = $derived(
    maxConcurrency != null || !!cycleAnchor || (showsExtraUsage(extraUsageAdapter) && extraUsage !== '')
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
      current ? { kind: 'update', body: input, current } : { kind: 'create', body: input, requestId }
    );
  }
</script>

<ResourceEditorForm
  title="account"
  {allowed}
  {validate}
  {persist}
  {onDraftChange}
  {onBusyChange}
  {onSaved}
  {onCancel}
  referenceError={credentials.error || provider.error}
  {enrolling}
  saveBlocked={profilePending}
>
  {#snippet children({ fieldErrors, busy, markDirty })}
    <SubscriptionProviderPicker
      {projectId}
      bind:providerId
      disabled={!!current || enrolling || busy}
      error={fieldErrors.providerId}
      onSelected={({ suggestedName }) => {
        credentialId = '';
        if (!current && !name.trim() && suggestedName) name = suggestedName;
        markDirty();
      }}
    />

    {#if providerId}
      {#if enrolledGrants.length > 0 || credentialId}
        <SelectField
          label="Enrolled credential"
          error={fieldErrors.credentialId}
          hint="Must keep the same upstream account."
          full
          bind:value={credentialId}
          disabled={enrolling}
          placeholder="Choose an enrolled grant"
          options={enrolledGrants.map((credential) => ({
            value: credential.id,
            label: `Version ${credential.version} · ${credential.grant?.principal ?? ''}${credential.revoked_at ? ' · revoked' : ''}`
          }))}
        >
          {#if credentialId && !enrolledGrants.some((c) => c.id === credentialId)}
            <option value={credentialId}>{credentialId} · current selection</option>
          {/if}
        </SelectField>
      {:else if fieldErrors.credentialId}
        <FieldError id={`${id}-credential-error`} message={fieldErrors.credentialId} />
      {/if}

      {#key providerId}
        <AccountEnrollment
          {providerId}
          allowed={allowed && !busy}
          compact={!!credentialId}
          onComplete={(id) => {
            credentialId = id;
            markDirty();
          }}
          onBusyChange={(value) => (enrolling = value)}
        />
      {/key}
    {/if}

    <InputField
      label="Account name"
      error={fieldErrors.name}
      full
      bind:value={name}
      maxlength={100}
      placeholder="e.g. Team Codex Pro"
    />

    <ModelTagInput
      label="Native models"
      bind:models
      suggestions={modelSuggestions}
      suggestionLabel="Suggested models"
      hint={profileMeta?.modelHint ?? 'Exact model IDs forwarded to the subscription. Press Enter or comma to add.'}
      error={fieldErrors.models}
      onchange={markDirty}
    />

    <CheckField label="Enabled" bind:checked={enabled} />

    <Advanced label="Limits & plan options" open={hasAdvancedValues}>
      <InputField
        label="Maximum simultaneous generations"
        hint="Optional shared concurrency cap."
        error={fieldErrors.maxConcurrency}
        full
        type="number"
        min="1"
        max="2147483647"
        step="1"
        bind:value={maxConcurrency}
        placeholder="No limit"
      />
      {#if qwenTokenPlan}
        <InputField
          label="Subscription cycle anchor"
          hint="Optional monthly quota reset anchor."
          full
          type="date"
          bind:value={cycleAnchor}
        />
      {/if}
      {#if showsExtraUsage(extraUsageAdapter)}
        <SelectField
          label="Extra Usage (Kimi)"
          hint="Whether paid overage fallback is enabled on this account."
          full
          bind:value={extraUsage}
          placeholder="Not recorded"
          options={[
            { value: 'true', label: 'On' },
            { value: 'false', label: 'Off' }
          ]}
        />
      {/if}
    </Advanced>
  {/snippet}
</ResourceEditorForm>
