<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import { pluginQueries } from '#lib/domain/plugins/api.js';
  import QueryError from '#lib/components/QueryError.svelte';
  import InlinePluginSetup from './InlinePluginSetup.svelte';
  import { resolve } from '$app/paths';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type { ProviderCredential } from '#lib/domain/providers/api.js';
  import type { CodeAccount, CodeClient } from '../api.js';
  import AccountEnrollment from '../accounts/AccountEnrollment.svelte';
  import { suggestedAdapterModels, subscriptionProfileMeta } from '../inventory.js';
  import ModelTagInput from '../ModelTagInput.svelte';
  import { adapterLabel, clientLabels } from '../presentation.js';
  import SubscriptionProviderPicker from '../accounts/SubscriptionProviderPicker.svelte';
  import { holds } from '#lib/session/authorization.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  let {
    projectId,
    plugin = $bindable(false),
    onActivated,
    waiting,
    retryAccounts,
    preferredClient = $bindable<CodeClient | undefined>(),
    accountMode = $bindable<'new' | 'existing'>(),
    selectedAccountId = $bindable(),
    providerId = $bindable(),
    credentialId = $bindable(),
    accountName = $bindable(),
    accountModels = $bindable<string[]>(),
    enrolling = $bindable(),
    creating = $bindable(false),
    eligibleAccounts,
    enrolledCredentials,
    profileId,
    loading = false,
    error,
    onContinue,
    onCancel,
    onManual
  }: {
    projectId: string;
    plugin?: boolean;
    onActivated?: (id: string) => void;
    waiting?: boolean;
    retryAccounts?: () => Promise<unknown>;
    preferredClient?: CodeClient;
    accountMode: 'new' | 'existing';
    selectedAccountId: string;
    providerId: string;
    credentialId: string;
    accountName: string;
    accountModels: string[];
    enrolling: boolean;
    creating?: boolean;
    eligibleAccounts: readonly CodeAccount[];
    enrolledCredentials: readonly ProviderCredential[];
    profileId?: string | null;
    loading?: boolean;
    error: string;
    onContinue: () => void;
    onCancel: () => void;
    onManual?: () => void;
  } = $props();

  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/code/plugin-runners/managed'));
  const runtime = createQuery(() => ({ ...pluginQueries.runtime(), enabled: canManage }));
  const profile = $derived(subscriptionProfileMeta(profileId));
  const suggestions = $derived(suggestedAdapterModels(eligibleAccounts, profile?.adapter));
  const clients = [
    ...Object.entries(clientLabels).map(([value, label]) => ({ value, label })),
    { value: '', label: 'Choose later' }
  ];
  const selected = $derived(eligibleAccounts.find((account) => account.id === selectedAccountId));
  const busy = $derived(enrolling || creating);
</script>

<div class="stack">
  <fieldset class="clients" disabled={busy}>
    <SegmentedRadioGroup
      label="Which client are you using?"
      name="setup-client"
      value={preferredClient ?? ''}
      items={clients}
      onChange={(value) => (preferredClient = value ? (value as CodeClient) : undefined)}
    />
  </fieldset>
  {#if waiting}
    <Skeleton label="Loading activated account…" rows={2} />
    <Button onclick={retryAccounts}>Reload accounts</Button>
  {:else if plugin && canManage && runtime.data?.enabled && onActivated}
    <Button class="self-start" disabled={busy} onclick={() => (plugin = false)}>Back to subscriptions</Button>
    <InlinePluginSetup {projectId} {onActivated} bind:busy={enrolling} />
  {:else}
    {#if onActivated && runtime.isError}<QueryError query={runtime} title="Could not load the plugin runtime" />{/if}
    {#if canManage && runtime.data?.enabled && onActivated}
      <Button class="self-start" disabled={busy} busy={false} onclick={() => (plugin = true)}>
        Connect a Magpie / community provider
      </Button>
    {/if}
    {#if eligibleAccounts.length}
      <SelectField
        label="Subscription account"
        full
        disabled={busy}
        placeholder="Choose an account"
        value={accountMode === 'new' ? 'new' : selectedAccountId}
        onchange={(event) => {
          const value = event.currentTarget.value;
          accountMode = value === 'new' ? 'new' : 'existing';
          selectedAccountId = value === 'new' ? '' : value;
        }}
        options={[
          ...eligibleAccounts.map((account) => ({
            value: account.id,
            label: `${account.name} · ${adapterLabel(account.adapter)}`
          })),
          { value: 'new', label: 'Connect a new subscription' }
        ]}
      />
    {/if}

    {#if accountMode === 'existing'}
      {#if selected}
        <p class="section-help">Models available on this account · {selected.models.join(', ')}</p>
      {/if}
    {:else}
      <SubscriptionProviderPicker
        {projectId}
        bind:providerId
        bind:creatingConnection={creating}
        guided
        disabled={enrolling}
        onSelected={({ suggestedName }) => {
          credentialId = '';
          accountModels = [];
          accountName = suggestedName ?? '';
        }}
      />

      {#if providerId}
        {#if enrolledCredentials.length === 1 && credentialId === enrolledCredentials[0].id}
          <p>Signed in as <strong>{enrolledCredentials[0].grant?.principal || accountName}</strong></p>
        {:else if enrolledCredentials.length > 1}
          <SelectField
            label="Signed-in account"
            placeholder="Choose a sign-in"
            full
            disabled={enrolling}
            bind:value={credentialId}
            options={enrolledCredentials.map((cred) => ({
              value: cred.id,
              label: `${cred.grant?.principal ?? ''} · Version ${cred.version}`
            }))}
          />
        {/if}
        {#key providerId}
          <AccountEnrollment
            {providerId}
            allowed={true}
            compact={!!credentialId}
            onComplete={(id) => (credentialId = id)}
            onBusyChange={(busy) => (enrolling = busy)}
          />
        {/key}
        {#if credentialId}
          <fieldset class="stack" disabled={busy}>
            <ModelTagInput
              label="Models to use"
              bind:models={accountModels}
              {suggestions}
              suggestionLabel="Suggested models"
              hint={profile?.modelHint ??
                'Enter the model IDs your subscription supports. Press Enter to add each one.'}
            />
            <Advanced label="Account name" open={!accountName.trim()}>
              <InputField label="Account name" full type="text" bind:value={accountName} maxlength={100} />
            </Advanced>
          </fieldset>
        {/if}
      {/if}
    {/if}

    {#if !busy && !providerId}
      <div class="alternate">
        {#if access.allows('GET /api/v1/code/plugin-runners') && (holds(access.user, 'keys') || access.allows('POST /api/v1/code/plugin-builds'))}
          <a href={resolve('code-mode/accounts?panel=runners')}>Pair a runner</a>
        {/if}
        {#if onManual}<button class="text-button" type="button" onclick={onManual}>
            Configure a paid API route
          </button>{/if}
      </div>
    {/if}
    <FormErrorSummary message={error} />
    <div class="form-actions is-sticky">
      <Button
        variant="primary"
        disabled={busy || loading || (accountMode === 'new' && !credentialId)}
        busy={creating}
        onclick={onContinue}
      >
        Continue
      </Button>
      <Button disabled={busy} onclick={onCancel}>Cancel</Button>
    </div>
  {/if}
</div>

<style>
  .alternate {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 1rem;
    font-size: var(--text-body-sm);
  }
  @media (max-width: 32rem) {
    .clients :global(.segmented-root) {
      display: grid;
      grid-template-columns: 1fr 1fr;
    }
    .clients :global(.segment) {
      width: 100%;
      justify-content: center;
    }
  }
</style>
