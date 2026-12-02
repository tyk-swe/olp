<script lang="ts">
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import type { CodePool } from './api';
  import { poolKindLabels } from './presentation';

  let {
    routeSlug = $bindable(),
    poolMode = $bindable<'new' | 'existing'>(),
    selectedPoolId = $bindable(),
    poolName = $bindable(),
    poolKind = $bindable<CodePool['kind']>(),
    keyIds = $bindable<string[]>(),
    chatToAntigravity = $bindable(false),
    requiresAntigravityOptIn = false,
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
    chatToAntigravity?: boolean;
    requiresAntigravityOptIn?: boolean;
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

<div class="wizard-body">
  <FormField
    label="Route slug"
    hint={`Clients connect to /code/${routeSlug.trim() || 'your-slug'}`}
    error={undefined}
    full
  >
    {#snippet control(attributes)}
      <input
        {...attributes}
        type="text"
        bind:value={routeSlug}
        maxlength="100"
        disabled={busy || slugLocked}
      />
    {/snippet}
  </FormField>

  {#if existingPools.length > 0 && canReusePool}
    <div class="mode-switch">
      <button
        type="button"
        class="button button-sm"
        class:button-primary={poolMode === 'new'}
        class:button-secondary={poolMode !== 'new'}
        disabled={busy || publishPending}
        onclick={() => (poolMode = 'new')}
      >
        Create new pool
      </button>
      <button
        type="button"
        class="button button-sm"
        class:button-primary={poolMode === 'existing'}
        class:button-secondary={poolMode !== 'existing'}
        disabled={busy || publishPending}
        onclick={() => {
          poolMode = 'existing';
          if (!selectedPoolId && existingPools[0]) {
            selectedPoolId = existingPools[0].id;
          }
        }}
      >
        Use existing pool
      </button>
    </div>
  {/if}

  {#if poolMode === 'existing' && canReusePool}
    <FormField label="Account pool" error={undefined} full>
      {#snippet control(attributes)}
        <select
          {...attributes}
          bind:value={selectedPoolId}
          disabled={busy || publishPending}
        >
          {#each existingPools as pool (pool.id)}
            <option value={pool.id}>
              {pool.name} · {poolKindLabels[pool.kind]}
            </option>
          {/each}
        </select>
      {/snippet}
    </FormField>
  {:else}
    <div class="pool-row">
      <FormField label="Pool name" error={undefined}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="text"
            bind:value={poolName}
            maxlength="100"
            disabled={busy || publishPending}
          />
        {/snippet}
      </FormField>
      <FormField label="Pool access" error={undefined}>
        {#snippet control(attributes)}
          <select
            {...attributes}
            bind:value={poolKind}
            disabled={busy || poolKindLocked || publishPending}
            onchange={() => (keyIds = [])}
          >
            <option value="personal">Personal (your keys)</option>
            <option value="shared">Shared (selected project keys)</option>
          </select>
        {/snippet}
      </FormField>
    </div>

    <fieldset class="keys-fieldset">
      <legend>Authorized OLP API keys</legend>
      {#if projectKeys.length}
        {#each projectKeys as key (key.id)}
          <label class="check-field">
            <input
              type="checkbox"
              bind:group={keyIds}
              value={key.id}
              disabled={busy || publishPending}
            />
            <span>{key.name}</span>
            <small class="muted">{key.created_by_email}</small>
          </label>
        {/each}
      {:else}
        <Callout tone="warning">
          No matching active API keys in this project yet. You can publish now
          and assign keys later under Pools, or create one first.
          {#snippet actions()}
            <a
              class="button button-secondary button-sm"
              href={resolve('keys/new')}
            >
              Create API key
            </a>
          {/snippet}
        </Callout>
      {/if}
    </fieldset>
  {/if}

  {#if requiresAntigravityOptIn}
    <div class="form-field">
      <label class="check-field">
        <input
          type="checkbox"
          bind:checked={chatToAntigravity}
          disabled={busy || publishPending}
        />
        Enable Chat Completions translation through Antigravity
      </label>
      <small>
        Required for Antigravity Gemini models over Chat Completions. Applies
        the Antigravity compatibility profile; media and signed reasoning are
        refused.
      </small>
    </div>
  {/if}

  {#if error}
    <p class="field-error" role="alert">{error}</p>
  {/if}

  <div class="form-actions is-sticky">
    <button
      type="button"
      class="button button-primary"
      disabled={busy}
      aria-busy={busy}
      onclick={onSubmit}
    >
      {busy
        ? 'Publishing…'
        : publishPending
          ? 'Retry publish'
          : 'Create & publish route'}
    </button>
    <button
      type="button"
      class="button button-secondary"
      disabled={busy || publishPending}
      onclick={onBack}
    >
      Back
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

  .pool-row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 0.75rem;
  }

  .keys-fieldset {
    display: grid;
    gap: 0.5rem;
    padding: 0;
    margin: 0;
  }

  .keys-fieldset legend {
    margin-bottom: 0.35rem;
    font-weight: 600;
  }

  .muted {
    color: var(--foreground-muted);
  }
</style>
