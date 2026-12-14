<script lang="ts">
  import { resolve } from '$app/paths';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { WizardSubmission } from './setupWizard.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import type { CodePool } from '#lib/features/code-mode/api.js';
  import { pairedRunnerWarning, poolKindLabels } from '#lib/features/code-mode/presentation.js';

  let {
    routeSlug = $bindable(),
    poolMode = $bindable<'new' | 'existing'>(),
    selectedPoolId = $bindable(),
    poolName = $bindable(),
    poolKind = $bindable<CodePool['kind']>(),
    keyIds = $bindable<string[]>(),
    translation = $bindable(false),
    usesRunner,
    translationProvider,
    canCreatePool,
    poolKindLocked = false,
    slugLocked = false,
    publishPending = false,
    existingPools,
    canReusePool,
    projectKeys,
    busy,
    error,
    onSubmit,
    onBack
  }: {
    routeSlug: string;
    poolMode: 'new' | 'existing';
    selectedPoolId: string;
    poolName: string;
    poolKind: CodePool['kind'];
    keyIds: string[];
    translation?: boolean;
    usesRunner: boolean;
    translationProvider: WizardSubmission['translationProvider'];
    canCreatePool: boolean;
    poolKindLocked?: boolean;
    slugLocked?: boolean;
    publishPending?: boolean;
    existingPools: readonly CodePool[];
    canReusePool: boolean;
    projectKeys: readonly ApiKey[];
    busy: boolean;
    error: string;
    onSubmit: () => void;
    onBack: () => void;
  } = $props();
</script>

<div class="wizard-body stack">
  <fieldset class="stack" disabled={busy}>
    <InputField
      label="Route slug"
      hint={`Clients connect to /code/${routeSlug.trim() || 'your-slug'}`}
      full
      type="text"
      bind:value={routeSlug}
      maxlength={100}
      disabled={slugLocked}
    />

    {#if canCreatePool && canReusePool}
      <div class="mode-switch">
        <Button
          small
          variant={poolMode === 'new' ? 'primary' : 'secondary'}
          disabled={publishPending}
          onclick={() => (poolMode = 'new')}
        >
          Create new pool
        </Button>
        <Button
          small
          variant={poolMode === 'existing' ? 'primary' : 'secondary'}
          disabled={publishPending}
          onclick={() => {
            poolMode = 'existing';
            if (!selectedPoolId && existingPools[0]) selectedPoolId = existingPools[0].id;
          }}
        >
          Use existing pool
        </Button>
      </div>
    {/if}

    {#if poolMode === 'existing'}
      <SelectField
        label="Account pool"
        full
        bind:value={selectedPoolId}
        disabled={publishPending}
        options={existingPools.map((pool) => ({
          value: pool.id,
          label: `${pool.name} · ${poolKindLabels[pool.kind]}`
        }))}
      />
    {:else}
      <div class="pool-row">
        <InputField label="Pool name" type="text" bind:value={poolName} maxlength={100} disabled={publishPending} />
        <SelectField
          label="Pool access"
          bind:value={poolKind}
          disabled={poolKindLocked || publishPending}
          onchange={() => (keyIds = [])}
          options={[
            { value: 'personal', label: 'Personal (your keys)' },
            { value: 'shared', label: 'Shared (selected project keys)' }
          ]}
        />
      </div>

      {#if usesRunner}
        <p>
          To share a paired account, offer it under Sharing. Both approvals attach it to the shared pool automatically.
        </p>
      {/if}
      <fieldset class="keys-fieldset">
        <legend>Authorized OLP API keys</legend>
        {#if projectKeys.length}
          {#each projectKeys as key (key.id)}
            <label class="check-field">
              <input type="checkbox" bind:group={keyIds} value={key.id} disabled={publishPending} />
              <span>{key.name}</span>
              <small class="muted">{key.created_by_email}</small>
            </label>
          {/each}
        {:else}
          <Callout tone="warning">
            No matching active API keys in this project yet. You can publish now and assign keys later under Pools, or
            create one first.
            {#snippet actions()}
              <a class="button button-secondary button-sm" href={resolve('keys/new')}> Create API key </a>
            {/snippet}
          </Callout>
        {/if}
      </fieldset>
    {/if}

    {#if usesRunner}
      <Callout tone="warning">{pairedRunnerWarning}</Callout>
    {/if}

    <div class="form-field">
      <CheckField label="Translate between client protocols" bind:checked={translation} disabled={publishPending} />
      <small>
        {translationProvider
          ? `Required for clients to use this ${translationProvider} route. Requests and replies are translated over HTTP.`
          : 'Lets every coding client use this route when the subscription speaks another protocol. Requests and replies are translated over HTTP.'}
      </small>
    </div>
  </fieldset>
  <FormErrorSummary message={error} />

  <div class="form-actions is-sticky">
    <Button variant="primary" {busy} onclick={onSubmit}>
      {busy ? 'Publishing…' : publishPending ? 'Retry publish' : 'Create & publish route'}
    </Button>
    <Button disabled={busy || publishPending} onclick={onBack}>Back</Button>
  </div>
</div>

<style>
  .mode-switch {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }

  .pool-row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 0.75rem;
  }

  .keys-fieldset {
    display: grid;
    gap: 0.5rem;
  }

  .keys-fieldset legend {
    margin-bottom: 0.35rem;
    font-weight: 600;
  }
</style>
