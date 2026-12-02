<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import type { ProviderCredential } from '#lib/domain/providers/api.js';
  import type { CodeAccount } from './api';
  import AccountEnrollment from './AccountEnrollment.svelte';
  import { subscriptionProfileMeta } from './inventory';
  import ModelTagInput from './ModelTagInput.svelte';
  import { adapterLabel } from './presentation';
  import SubscriptionProviderPicker from './SubscriptionProviderPicker.svelte';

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

<div class="wizard-body">
  {#if eligibleAccounts.length > 0}
    <div class="mode-switch">
      <button
        type="button"
        class="button button-sm"
        class:button-primary={accountMode === 'new'}
        class:button-secondary={accountMode !== 'new'}
        disabled={enrolling || providerLocked}
        onclick={() => (accountMode = 'new')}
      >
        Connect new subscription
      </button>
      <button
        type="button"
        class="button button-sm"
        class:button-primary={accountMode === 'existing'}
        class:button-secondary={accountMode !== 'existing'}
        disabled={enrolling || providerLocked}
        onclick={() => {
          accountMode = 'existing';
          if (!selectedAccountId && eligibleAccounts[0]) {
            selectedAccountId = eligibleAccounts[0].id;
          }
        }}
      >
        Use existing account ({eligibleAccounts.length})
      </button>
    </div>
  {/if}

  {#if accountMode === 'existing'}
    <FormField label="Subscription account" error={undefined} full>
      {#snippet control(attributes)}
        <select {...attributes} bind:value={selectedAccountId}>
          {#each eligibleAccounts as account (account.id)}
            <option value={account.id}>
              {account.name} · {adapterLabel(account.adapter)} ({account.models
                .length} models)
            </option>
          {/each}
        </select>
      {/snippet}
    </FormField>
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
        <FormField label="Enrolled credential" error={undefined} full>
          {#snippet control(attributes)}
            <select {...attributes} bind:value={credentialId}>
              {#each enrolledCredentials as cred (cred.id)}
                <option value={cred.id}>
                  Version {cred.version} · {cred.grant?.principal}
                </option>
              {/each}
            </select>
          {/snippet}
        </FormField>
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

      <FormField label="Account name" error={undefined} full>
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="text"
            bind:value={accountName}
            maxlength="100"
            placeholder="e.g. Team Codex Pro"
          />
        {/snippet}
      </FormField>

      <ModelTagInput
        label="Native models"
        bind:models={accountModels}
        hint={profileHint ??
          'Add the exact model IDs your subscription provides. Press Enter or comma to add.'}
      />
    {/if}
  {/if}

  {#if error}
    <p class="field-error" role="alert">{error}</p>
  {/if}

  <div class="form-actions is-sticky">
    <button
      type="button"
      class="button button-primary"
      disabled={enrolling}
      onclick={onContinue}
    >
      Continue
    </button>
    <button
      type="button"
      class="button button-secondary"
      disabled={enrolling}
      onclick={onCancel}
    >
      Cancel
    </button>
  </div>
</div>

<style>
  .wizard-body {
    display: grid;
    gap: 1rem;
  }

  .mode-switch {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
</style>
