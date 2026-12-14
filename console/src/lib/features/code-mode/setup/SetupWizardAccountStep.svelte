<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { ProviderCredential } from '#lib/domain/providers/api.js';
  import type { CodeAccount } from '#lib/features/code-mode/api.js';
  import AccountEnrollment from '#lib/features/code-mode/accounts/AccountEnrollment.svelte';
  import { subscriptionProfileMeta } from '#lib/features/code-mode/inventory.js';
  import ModelTagInput from '#lib/features/code-mode/ModelTagInput.svelte';
  import { adapterLabel } from '#lib/features/code-mode/presentation.js';
  import SubscriptionProviderPicker from '#lib/features/code-mode/accounts/SubscriptionProviderPicker.svelte';

  let {
    projectId,
    accountMode = $bindable<'new' | 'existing'>(),
    selectedAccountId = $bindable(),
    providerId = $bindable(),
    credentialId = $bindable(),
    accountName = $bindable(),
    accountModels = $bindable<string[]>(),
    enrolling = $bindable(),
    providerLocked = false,
    eligibleAccounts,
    enrolledCredentials,
    error,
    onContinue,
    onCancel
  }: {
    projectId: string;
    accountMode: 'new' | 'existing';
    selectedAccountId: string;
    providerId: string;
    credentialId: string;
    accountName: string;
    accountModels: string[];
    enrolling: boolean;
    providerLocked?: boolean;
    eligibleAccounts: readonly CodeAccount[];
    enrolledCredentials: readonly ProviderCredential[];
    error: string;
    onContinue: () => void;
    onCancel: () => void;
  } = $props();

  let profileHint = $state<string | undefined>(undefined);
</script>

<div class="wizard-body stack">
  <fieldset class="stack" disabled={enrolling}>
    {#if eligibleAccounts.length > 0}
      <div class="mode-switch">
        <Button
          small
          variant={accountMode === 'new' ? 'primary' : 'secondary'}
          disabled={enrolling || providerLocked}
          onclick={() => (accountMode = 'new')}
        >
          Connect new subscription
        </Button>
        <Button
          small
          variant={accountMode === 'existing' ? 'primary' : 'secondary'}
          disabled={enrolling || providerLocked}
          onclick={() => {
            accountMode = 'existing';
            if (!selectedAccountId && eligibleAccounts.length === 1) selectedAccountId = eligibleAccounts[0].id;
          }}
        >
          Use existing account ({eligibleAccounts.length})
        </Button>
      </div>
    {/if}

    {#if accountMode === 'existing'}
      <SelectField
        label="Subscription account"
        placeholder="Choose an account"
        full
        bind:value={selectedAccountId}
        options={eligibleAccounts.map((account) => ({
          value: account.id,
          label: `${account.name} · ${adapterLabel(account.adapter)} (${account.models.length} models)`
        }))}
      />
    {:else}
      <SubscriptionProviderPicker
        {projectId}
        bind:providerId
        disabled={enrolling || providerLocked}
        onSelected={({ profileId, suggestedName }) => {
          credentialId = '';
          if (suggestedName && !accountName) accountName = suggestedName;
          profileHint = subscriptionProfileMeta(profileId)?.modelHint;
        }}
      />

      {#if providerId}
        {#if enrolledCredentials.length > 0}
          <SelectField
            label="Enrolled credential"
            full
            bind:value={credentialId}
            options={enrolledCredentials.map((cred) => ({
              value: cred.id,
              label: `Version ${cred.version} · ${cred.grant?.principal ?? ''}`
            }))}
          />
        {/if}
        {#key providerId}
          <AccountEnrollment
            {providerId}
            allowed={true}
            compact={enrolledCredentials.length > 0}
            onComplete={(id) => (credentialId = id)}
            onBusyChange={(busy) => (enrolling = busy)}
          />
        {/key}

        <InputField
          label="Account name"
          full
          type="text"
          bind:value={accountName}
          maxlength={100}
          placeholder="e.g. Team Codex Pro"
        />

        <ModelTagInput
          label="Native models"
          bind:models={accountModels}
          hint={profileHint ?? 'Add the exact model IDs your subscription provides. Press Enter or comma to add.'}
        />
      {/if}
    {/if}
  </fieldset>
  <FormErrorSummary message={error} />

  <div class="form-actions is-sticky">
    <Button variant="primary" disabled={enrolling} onclick={onContinue}>Continue</Button>
    <Button disabled={enrolling} onclick={onCancel}>Cancel</Button>
  </div>
</div>

<style>
  .mode-switch {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
</style>
