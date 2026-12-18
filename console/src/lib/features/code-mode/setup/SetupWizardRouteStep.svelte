<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import { checkClientCompatibility, codeKeys, type CodeClient, type CodePool } from '../api.js';
  import { clientLabel, pairedRunnerWarning, poolKindLabels } from '../presentation.js';
  import type { KeyChoice, WizardSubmission } from './setupWizard.js';

  let {
    projectId,
    accountName,
    adapter,
    models,
    preferredClient,
    routeSlug = $bindable(),
    poolMode = $bindable<'new' | 'existing'>(),
    selectedPoolId = $bindable(),
    poolName = $bindable(),
    poolKind = $bindable<CodePool['kind']>(),
    keyIds = $bindable<string[] | undefined>(),
    keyChoice = $bindable<KeyChoice>(),
    translationChoice = $bindable(),
    canCreateKey,
    usesRunner,
    translationProvider,
    canCreatePool,
    paired,
    publishPending,
    existingPools,
    canReusePool,
    projectKeys,
    keysError,
    poolSaved,
    routeSaved,
    busy,
    error,
    onSubmit,
    onBack
  }: {
    projectId: string;
    accountName: string;
    adapter: string;
    models: string[];
    preferredClient?: CodeClient;
    routeSlug: string;
    poolMode: 'new' | 'existing';
    selectedPoolId: string;
    poolName: string;
    poolKind: CodePool['kind'];
    keyIds: string[] | undefined;
    keyChoice: KeyChoice;
    translationChoice: boolean | undefined;
    canCreateKey: boolean;
    usesRunner: boolean;
    translationProvider: WizardSubmission['translationProvider'];
    canCreatePool: boolean;
    paired: boolean;
    publishPending: boolean;
    existingPools: readonly CodePool[];
    canReusePool: boolean;
    projectKeys: readonly ApiKey[];
    keysError: boolean;
    poolSaved: boolean;
    routeSaved: boolean;
    busy: boolean;
    error: string;
    onSubmit: (translation: boolean) => void;
    onBack: () => void;
  } = $props();

  const access = useRole();
  const existing = $derived(existingPools.find((pool) => pool.id === selectedPoolId));
  const check = createQuery(() => {
    const input = { project_id: projectId, adapter, models };
    return {
      queryKey: codeKeys.compatibility(input),
      queryFn: ({ signal }) => checkClientCompatibility(input, signal),
      enabled: !!preferredClient && !!adapter && models.length > 0 && !publishPending,
      retry: false
    };
  });
  const compatibility = $derived(check.data?.models ?? []);
  const native = $derived.by(() => {
    const client = preferredClient;
    return client ? compatibility.filter((item) => item.native_clients.includes(client)) : [];
  });
  const translated = $derived.by(() => {
    const client = preferredClient;
    return client ? compatibility.filter((item) => item.translated_clients.includes(client)) : [];
  });
  const translation = $derived(
    !!translationProvider || (translationChoice ?? (check.isSuccess && !native.length && translated.length > 0))
  );
  const supported = $derived(translation ? translated : native);
  const incompatible = $derived(!!preferredClient && !supported.length && !publishPending);
  const showTranslation = $derived(!!translationProvider || (translated.length > 0 && (incompatible || translation)));
  const needsKey = $derived(
    poolMode === 'new' &&
      (keyChoice === 'existing'
        ? !projectKeys.some((key) => keyIds?.includes(key.id))
        : keyChoice === 'create' && !canCreateKey)
  );
  const address = $derived(`/code/${routeSlug.trim() || 'your-route'}`);
</script>

{#snippet translate()}
  <CheckField
    label="Translate between client protocols"
    bind:checked={() => translation, (checked) => (translationChoice = checked)}
    disabled={!!translationProvider}
  />
  <small class="muted">
    {translationProvider ? `Required for ${translationProvider}. ` : ''}Translation uses HTTP. Some hosted tools and
    reasoning options may be unavailable.
  </small>
{/snippet}

<div class="stack">
  <fieldset class="stack" disabled={busy || publishPending}>
    <div class="summary">
      <strong>{accountName}{preferredClient ? ` · ${clientLabel(preferredClient)}` : ''}</strong>
      <code>{address}</code>
    </div>
    {#if canCreatePool}
      <fieldset disabled={poolSaved}>
        <SegmentedRadioGroup
          label="Who can use this?"
          name="setup-access"
          value={poolMode === 'existing' ? 'existing' : poolKind}
          items={[
            { value: 'personal', label: 'Just me' },
            ...(paired ? [] : [{ value: 'shared', label: 'Selected project keys' }]),
            ...(canReusePool ? [{ value: 'existing', label: 'Use existing pool' }] : [])
          ]}
          onChange={(value) => {
            poolMode = value === 'existing' ? 'existing' : 'new';
            poolKind = value === 'shared' ? 'shared' : 'personal';
            keyIds = undefined;
          }}
        />
      </fieldset>
    {/if}
    {#if poolMode === 'existing'}
      <SelectField
        label="Account pool"
        full
        bind:value={selectedPoolId}
        options={existingPools.map((pool) => ({
          value: pool.id,
          label: `${pool.name} · ${poolKindLabels[pool.kind]}`
        }))}
      />
      {#if existing}
        <p class="section-help">
          {existing.api_key_ids.length
            ? 'The keys already assigned to this pool keep their access.'
            : 'No keys assigned. Add one in Pools after publishing.'}
        </p>
      {/if}
    {:else}
      {#if paired}
        <p class="section-help">To share this runner, request approval under Paired account sharing in Accounts.</p>
      {:else if poolKind === 'shared'}
        <p class="section-help">
          Anyone with a selected key can use this subscription. Shared pools cannot be made personal later.
        </p>
      {/if}

      <fieldset class="keys">
        <legend>OLP API key</legend>
        {#if projectKeys.length}
          <label class="check-field">
            <input type="radio" name="setup-key" value="existing" bind:group={keyChoice} />Use existing keys
          </label>
          {#if keyChoice === 'existing'}
            <div class="choices">
              {#each projectKeys as key (key.id)}
                <label class="check-field">
                  <input type="checkbox" bind:group={keyIds} value={key.id} />
                  <span>{key.name}</span>
                  {#if poolKind === 'shared'}<small class="muted">{key.created_by_email}</small>{/if}
                </label>
              {/each}
            </div>
          {/if}
        {:else}
          <p class="section-help">
            {keysError
              ? 'Could not load key access.'
              : !access.allows('GET /api/v1/api-keys')
                ? 'You do not have permission to list project keys.'
                : 'No matching inference keys available.'}
          </p>
        {/if}
        {#if canCreateKey}
          <label class="check-field">
            <input type="radio" name="setup-key" value="create" bind:group={keyChoice} />Create a key for this route
            after publishing
          </label>
        {/if}
        <label class="check-field">
          <input type="radio" name="setup-key" value="later" bind:group={keyChoice} />Assign keys later
        </label>
      </fieldset>
    {/if}

    {#if usesRunner}
      <Callout tone="warning">{pairedRunnerWarning}</Callout>
    {/if}
    {#if preferredClient && !publishPending}
      {#if !adapter || !models.length}
        <Callout tone="warning">Choose an account with supported models.</Callout>
      {:else if check.isError}
        <Callout tone="danger">
          Could not check compatibility with {clientLabel(preferredClient)}.
          {#snippet actions()}<Button small onclick={() => check.refetch()}>Retry</Button>{/snippet}
        </Callout>
      {:else if check.isPending}
        <p role="status">Checking client compatibility…</p>
      {:else if incompatible}
        <Callout tone="warning">
          {translated.length
            ? `Enable translation to use ${clientLabel(preferredClient)} with this account.`
            : `No selected models support ${clientLabel(preferredClient)}. Go back to change your client or account.`}
        </Callout>
      {:else if supported.length < models.length}
        <p class="section-help">
          {clientLabel(preferredClient)} can use {supported.map((item) => item.model).join(', ')} with these settings.
        </p>
      {/if}
    {/if}

    {#if showTranslation}
      <div>{@render translate()}</div>
    {/if}
    <Advanced label="Route settings" open={!!error}>
      <InputField
        label="Route slug"
        hint="The address cannot change after creation."
        full
        type="text"
        bind:value={routeSlug}
        disabled={routeSaved}
        maxlength={100}
      />
      {#if poolMode === 'new'}
        <InputField label="Pool name" type="text" bind:value={poolName} maxlength={100} />
      {/if}
      {#if !showTranslation}
        <div>{@render translate()}</div>
      {/if}
    </Advanced>
  </fieldset>
  <FormErrorSummary message={error} />
  <div class="form-actions is-sticky">
    <Button
      variant="primary"
      {busy}
      disabled={incompatible || (!publishPending && needsKey)}
      onclick={() => onSubmit(translation)}
    >
      {busy ? 'Publishing…' : publishPending ? 'Retry publish' : 'Create and publish'}
    </Button>
    <Button disabled={busy || publishPending} onclick={onBack}>Back</Button>
  </div>
</div>

<style>
  .summary {
    display: grid;
    gap: 0.35rem;
    overflow-wrap: anywhere;
  }
  .summary code {
    color: var(--foreground-muted);
  }
  .keys,
  .choices {
    display: grid;
    gap: 0.5rem;
  }
  .choices {
    padding-left: 1.5rem;
  }
  .keys legend {
    margin-bottom: 0.5rem;
    font-weight: 500;
  }
</style>
